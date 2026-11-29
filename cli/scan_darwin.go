//go:build darwin && cgo

package cli

/*
#include <stdlib.h>
#include "scan_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime/cgo"
	"syscall"
	"unsafe"
)

type DirectoryRead struct {
	Records  []FileRecord
	Complete bool
	Err      error
}
type directoryCollector struct {
	ctx     context.Context
	path    string
	records []FileRecord
}

//export goScanEntry
func goScanEntry(name *C.char, metadata *C.lo_scan_meta, token C.uintptr_t) C.int {
	collector := cgo.Handle(token).Value().(*directoryCollector)
	if collector.ctx.Err() != nil {
		return 0
	}
	collector.records = append(collector.records, scanRecord(filepath.Join(collector.path, C.GoString(name)), metadata))
	return 1
}

func ReadDirectory(ctx context.Context, path string, bufferBytes int) DirectoryRead {
	if err := ctx.Err(); err != nil {
		return DirectoryRead{Err: err}
	}
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	collector := &directoryCollector{ctx: ctx, path: path}
	handle := cgo.NewHandle(collector)
	defer handle.Delete()
	if bufferBytes <= 0 {
		return DirectoryRead{Err: fmt.Errorf("无效目录读取缓冲区")}
	}
	code := C.lo_scan_dir(name, C.size_t(bufferBytes), C.uintptr_t(handle))
	var err error
	if code != 0 {
		err = fmt.Errorf("%s: %w", path, syscall.Errno(code))
	}
	return DirectoryRead{Records: collector.records, Complete: code == 0, Err: err}
}
func ReadRecord(path string) (FileRecord, error) {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	var value C.lo_scan_meta
	if code := C.lo_scan_stat(name, &value); code != 0 {
		return FileRecord{}, fmt.Errorf("%s: %w", path, syscall.Errno(code))
	}
	return scanRecord(path, &value), nil
}
func scanFD(fd int, path string) (FileRecord, bool, error) {
	var value C.lo_scan_meta
	if code := C.lo_scan_fstat(C.int(fd), &value); code != 0 {
		return FileRecord{}, false, syscall.Errno(code)
	}
	return scanRecord(path, &value), value.regular != 0, nil
}
func scanRecord(path string, value *C.lo_scan_meta) FileRecord {
	return FileRecord{Path: path, IsDirectory: value.directory != 0, IsSymlink: value.symlink != 0,
		Device: uint64(value.device), Inode: uint64(value.inode), Bytes: int64(value.bytes),
		ModifiedNS: int64(value.modified_ns), ChangedNS: int64(value.changed_ns)}
}
