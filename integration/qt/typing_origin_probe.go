//go:build integration

package qtprobe

/*
#include <stdint.h>
int ue_origin_start(uint64_t handle);
int64_t ue_origin_field(int field);
int ue_origin_stop(void);
int ue_origin_style_supported(const char *name);
#include <stdlib.h>
*/
import "C"
import "unsafe"

// originStart ставит наблюдение каждого Paint в очередь GUI.
func originStart(handle uint64) bool { return C.ue_origin_start(C.uint64_t(handle)) != 0 }

// originField получает atomic измерение геометрии или raster.
func originField(field int) int64 { return int64(C.ue_origin_field(C.int(field))) }

// originStop завершает наблюдение, не меняя содержимое документа.
func originStop() { C.ue_origin_stop() }

// originStyleSupported отклоняет профиль с отсутствующим native style plugin.
func originStyleSupported(style string) bool {
	s := C.CString(style)
	defer C.free(unsafe.Pointer(s))
	return C.ue_origin_style_supported(s) != 0
}
