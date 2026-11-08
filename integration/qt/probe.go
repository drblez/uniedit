//go:build integration

// Package qtprobe содержит только test driver, не поставляется в приложении.
package qtprobe

/*
#cgo pkg-config: uniedit-ui Qt6Test
#cgo CXXFLAGS: -std=c++17 -DEXPORT_IMPORT_API= -I${SRCDIR}/../../third_party/scintilla/include -I${SRCDIR}/../../third_party/scintilla/src -I${SRCDIR}/../../third_party/scintilla/qt/ScintillaEditBase
#include <stdint.h>
#include <stdlib.h>
int ue_probe_drop_local(const char *path);
int ue_probe_sample_tabs(void);
int ue_probe_tabs(void);
int ue_probe_close_tab(int index);
int ue_probe_type(uint64_t view, uint32_t character);
int ue_probe_paint(uint64_t view);
int ue_probe_watch_start(void);
uint64_t ue_probe_max_gap_ns(void);
uint64_t ue_probe_heartbeats(void);
int ue_probe_modal(uint32_t milliseconds);
int ue_probe_modal_active(void);
*/
import "C"
import "unsafe"

func typeCharacter(view uint64, character byte) bool {
	return C.ue_probe_type(C.uint64_t(view), C.uint32_t(character)) != 0
}
func paintView(view uint64) bool          { return C.ue_probe_paint(C.uint64_t(view)) != 0 }
func watchStart() bool                    { return C.ue_probe_watch_start() != 0 }
func maxGuiGapMS() float64                { return float64(C.ue_probe_max_gap_ns()) / 1e6 }
func heartbeats() uint64                  { return uint64(C.ue_probe_heartbeats()) }
func startModal(milliseconds uint32) bool { return C.ue_probe_modal(C.uint32_t(milliseconds)) != 0 }
func modalActive() bool                   { return C.ue_probe_modal_active() != 0 }

func dropLocal(path string) bool {
	owned := C.CString(path)
	defer C.free(unsafe.Pointer(owned))
	return C.ue_probe_drop_local(owned) != 0
}
func sampleTabs() bool        { return C.ue_probe_sample_tabs() != 0 }
func tabCount() int           { return int(C.ue_probe_tabs()) }
func closeTab(index int) bool { return C.ue_probe_close_tab(C.int(index)) != 0 }
