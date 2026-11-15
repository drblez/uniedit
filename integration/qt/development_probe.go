//go:build integration

package qtprobe

/*
#include <stdint.h>
#include <stdlib.h>
int ue_probe_development_settings(const char *json);
int ue_probe_development_answered();
int ue_probe_development_command(unsigned message);
int ue_probe_development_state(uint64_t token);
uint64_t ue_probe_development_field(int field);
*/
import "C"
import "unsafe"

func developmentSettings(json string) bool {
	text := C.CString(json)
	defer C.free(unsafe.Pointer(text))
	return C.ue_probe_development_settings(text) != 0
}

func developmentAnswered() bool { return C.ue_probe_development_answered() != 0 }
func developmentCommand(message uint32) bool {
	return C.ue_probe_development_command(C.uint(message)) != 0
}
func sampleDevelopment(token uint64) bool {
	return C.ue_probe_development_state(C.uint64_t(token)) != 0
}
func developmentField(field int) uint64 {
	return uint64(C.ue_probe_development_field(C.int(field)))
}
