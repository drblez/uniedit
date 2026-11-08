#include "callbacks.h"
#include "_cgo_export.h"

static uint32_t write_from_go(uint64_t context,uint32_t stream,uint64_t offset,const uint8_t *bytes,uint32_t length) {
    return ue_go_lex_write(context,stream,offset,(uint8_t *)bytes,length);
}
ue_lex_callbacks ue_lex_go_callbacks(uint64_t context) {
    ue_lex_callbacks callbacks={sizeof(ue_lex_callbacks),UE_LEX_ABI_MAJOR,context,ue_go_lex_read,write_from_go,ue_go_lex_check};
    return callbacks;
}
