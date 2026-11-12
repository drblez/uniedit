//go:build integration

package qtprobe

/*
#include <stdint.h>
#include <stdlib.h>
int ue_typing_start(uint64_t handle,const char *text,int mode,int interval);
uint64_t ue_typing_field(int field);
int ue_typing_match(uint64_t handle,const char *text);
*/
import "C"
import "unsafe"

// typingStart доставляет символы независимо от темпа подтверждений Go.
func typingStart(handle uint64, text string, mode, interval int) bool {
	s := C.CString(text)
	defer C.free(unsafe.Pointer(s))
	return C.ue_typing_start(C.uint64_t(handle), s, C.int(mode), C.int(interval)) != 0
}

// typingField читает только atomic результат последнего GUI driver.
func typingField(field int) uint64 { return uint64(C.ue_typing_field(C.int(field))) }

// typingMatch ставит bounded oracle на GUI-поток, не вмешиваясь в ввод.
func typingMatch(handle uint64, text string) bool {
	s := C.CString(text)
	defer C.free(unsafe.Pointer(s))
	return C.ue_typing_match(C.uint64_t(handle), s) != 0
}
