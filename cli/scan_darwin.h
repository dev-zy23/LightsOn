#ifndef LIGHTSON_SCAN_H
#define LIGHTSON_SCAN_H
#include <stdint.h>
#include <stddef.h>
typedef struct lo_scan_meta {
    uint64_t device, inode;
    int64_t bytes, modified_ns, changed_ns;
    int directory, symlink, regular;
} lo_scan_meta;
int lo_scan_dir(const char *path, size_t buffer_bytes, uintptr_t handle);
int lo_scan_stat(const char *path, lo_scan_meta *out);
int lo_scan_fstat(int fd, lo_scan_meta *out);
#endif
