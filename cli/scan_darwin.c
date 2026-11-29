//go:build darwin && cgo

#include "scan_darwin.h"
#include <sys/attr.h>
#include <sys/stat.h>
#include <sys/vnode.h>
#include <fcntl.h>
#include <dirent.h>
#include <errno.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

extern int goScanEntry(char *, lo_scan_meta *, uintptr_t);

static int64_t lo_scan_ns(struct timespec t) {
    const int64_t scale = INT64_C(1000000000);
    if (t.tv_sec > INT64_MAX / scale) return INT64_MAX;
    if (t.tv_sec < INT64_MIN / scale) return INT64_MIN;
    return (int64_t)t.tv_sec * scale + t.tv_nsec;
}
static void lo_scan_convert(struct stat *s, lo_scan_meta *m) {
    *m = (lo_scan_meta){ .device = (uint64_t)s->st_dev, .inode = s->st_ino, .bytes = s->st_size,
        .modified_ns = lo_scan_ns(s->st_mtimespec), .changed_ns = lo_scan_ns(s->st_ctimespec),
        .directory = S_ISDIR(s->st_mode), .symlink = S_ISLNK(s->st_mode), .regular = S_ISREG(s->st_mode) };
}
int lo_scan_stat(const char *path, lo_scan_meta *out) {
    struct stat s; if (lstat(path, &s)) return errno; lo_scan_convert(&s, out); return 0;
}
int lo_scan_fstat(int fd, lo_scan_meta *out) {
    struct stat s; if (fstat(fd, &s)) return errno; lo_scan_convert(&s, out); return 0;
}
static int lo_scan_ordinary(int fd, uintptr_t handle) {
    int fresh = openat(fd, ".", O_RDONLY | O_DIRECTORY | O_CLOEXEC);
    if (fresh < 0) return errno;
    DIR *dir = fdopendir(fresh);
    if (!dir) { int code = errno; close(fresh); return code; }
    int result = 0;
    for (;;) {
        errno = 0;
        struct dirent *entry = readdir(dir);
        if (!entry) { if (errno) result = errno; break; }
        if (!strcmp(entry->d_name, ".") || !strcmp(entry->d_name, "..")) continue;
        struct stat s;
        if (fstatat(fd, entry->d_name, &s, AT_SYMLINK_NOFOLLOW)) { if (!result) result = errno; continue; }
        lo_scan_meta metadata; lo_scan_convert(&s, &metadata);
        if (!goScanEntry(entry->d_name, &metadata, handle)) { result = ECANCELED; break; }
    }
    closedir(dir); return result;
}
typedef struct __attribute__((packed, aligned(4))) {
    uint32_t length;
    attribute_set_t returned;
    attrreference_t name;
    dev_t device;
    fsobj_type_t type;
    struct timespec modified, changed;
    uint64_t inode;
} lo_scan_bulk;

int lo_scan_dir(const char *path, size_t capacity, uintptr_t handle) {
    int fd = open(path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
    if (fd < 0) return errno;
    size_t minimum = sizeof(lo_scan_bulk) + NAME_MAX + 1;
    if (capacity < minimum) capacity = minimum;
    void *buffer = malloc(capacity);
    if (!buffer) { close(fd); return ENOMEM; }
    struct attrlist requested = {0};
    requested.bitmapcount = ATTR_BIT_MAP_COUNT;
    requested.commonattr = ATTR_CMN_RETURNED_ATTRS | ATTR_CMN_NAME | ATTR_CMN_DEVID | ATTR_CMN_OBJTYPE |
        ATTR_CMN_MODTIME | ATTR_CMN_CHGTIME | ATTR_CMN_FILEID;
    requested.fileattr = ATTR_FILE_DATALENGTH;
    int result = 0, delivered = 0;
    for (;;) {
        int count = getattrlistbulk(fd, &requested, buffer, capacity, FSOPT_PACK_INVAL_ATTRS);
        if (count < 0) {
            int code = errno;
            if (!delivered && (code == ENOTSUP || code == EINVAL || code == ENOSYS || code == ENOTTY)) result = lo_scan_ordinary(fd, handle);
            else result = code;
            break;
        }
        if (!count) break;
        unsigned char *cursor = buffer, *end = cursor + capacity;
        for (int index = 0; index < count; index++) {
            uint32_t length;
            if ((size_t)(end-cursor) < sizeof(length)) { result = EIO; break; }
            memcpy(&length, cursor, sizeof(length));
            if (length < sizeof(lo_scan_bulk) || length > (size_t)(end-cursor)) { result = EIO; break; }
            lo_scan_bulk row; memcpy(&row, cursor, sizeof(row));
            intptr_t offset = (intptr_t)offsetof(lo_scan_bulk, name) + row.name.attr_dataoffset;
            if (!(row.returned.commonattr & ATTR_CMN_NAME) || offset < (intptr_t)sizeof(row) ||
                (size_t)offset >= length || !row.name.attr_length || row.name.attr_length > length-(size_t)offset) { result=EIO; break; }
            char *name = (char *)cursor + offset;
            if (!memchr(name, 0, row.name.attr_length) || strchr(name, '/')) { result=EIO; break; }
            attrgroup_t needed = ATTR_CMN_DEVID | ATTR_CMN_OBJTYPE | ATTR_CMN_MODTIME | ATTR_CMN_CHGTIME | ATTR_CMN_FILEID;
            lo_scan_meta metadata = {0};
            // File attributes are omitted for directories even with PACK_INVAL_ATTRS.
            // Directory path metadata also resolves APFS firmlink identities correctly.
            if ((row.returned.commonattr & needed) != needed || row.type == VDIR || row.type == VLNK ||
                (row.type != VDIR && !(row.returned.fileattr & ATTR_FILE_DATALENGTH))) {
                struct stat s;
                if (fstatat(fd, name, &s, AT_SYMLINK_NOFOLLOW)) { if (!result) result=errno; cursor+=length; continue; }
                lo_scan_convert(&s, &metadata);
            } else {
                off_t bytes;
                if (length < sizeof(row)+sizeof(bytes) || (size_t)offset < sizeof(row)+sizeof(bytes)) { result=EIO; break; }
                memcpy(&bytes, cursor+sizeof(row), sizeof(bytes));
                metadata=(lo_scan_meta){ .device=(uint64_t)row.device, .inode=row.inode, .bytes=bytes,
                    .modified_ns=lo_scan_ns(row.modified), .changed_ns=lo_scan_ns(row.changed),
                    .directory=row.type==VDIR, .regular=row.type==VREG };
            }
            delivered=1;
            if (!goScanEntry(name, &metadata, handle)) { result=ECANCELED; break; }
            cursor+=length;
        }
        if (result) break;
    }
    free(buffer); close(fd); return result;
}
