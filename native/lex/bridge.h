#ifndef UNIEDIT_LEX_BRIDGE_H
#define UNIEDIT_LEX_BRIDGE_H
#include <stdint.h>
#ifdef __cplusplus
#define UE_LEX_NOEXCEPT noexcept
extern "C" {
#else
#define UE_LEX_NOEXCEPT
#endif
enum { UE_LEX_ABI_MAJOR = 1, UE_LEX_MAX_PAGE = 65536, UE_LEX_MAX_CACHE = 32 * 1024 * 1024 };
typedef enum ue_lex_status {
    UE_LEX_OK = 0,
    UE_LEX_INVALID = 1,
    UE_LEX_CANCELLED = 2,
    UE_LEX_STALE = 3,
    UE_LEX_IO = 4,
    UE_LEX_RESOURCE = 5,
    UE_LEX_NEEDS_CONTIGUOUS = 6,
    UE_LEX_FAILURE = 7,
    UE_LEX_UNSUPPORTED = 8
} ue_lex_status;
typedef enum ue_lex_language { UE_LEX_JSON = 1, UE_LEX_XML = 2 } ue_lex_language;
typedef enum ue_lex_stream {
    UE_LEX_SOURCE = 0,
    UE_LEX_STYLES = 1,
    UE_LEX_LINES = 2,
    UE_LEX_STATES = 3,
    UE_LEX_FOLDS = 4
} ue_lex_stream;
typedef uint32_t (*ue_lex_read_fn)(uint64_t context, uint32_t stream, uint64_t offset, uint8_t *out,
                                   uint32_t length, uint64_t *read);
typedef uint32_t (*ue_lex_write_fn)(uint64_t context, uint32_t stream, uint64_t offset, const uint8_t *bytes,
                                    uint32_t length);
typedef uint32_t (*ue_lex_check_fn)(uint64_t context);
typedef struct ue_lex_callbacks {
    uint32_t size, major;
    uint64_t context;
    ue_lex_read_fn read;
    ue_lex_write_fn write;
    ue_lex_check_fn check;
} ue_lex_callbacks;
typedef struct ue_lex_request {
    uint32_t size, major, language, page_bytes;
    uint64_t operation_id, generation_id, source_bytes, cache_bytes;
} ue_lex_request;
typedef struct ue_lex_result {
    uint32_t size, major, status, reserved;
    uint64_t operation_id, generation_id, lines, style_bytes, state_bytes, fold_bytes, peak_cache_bytes;
} ue_lex_result;
// Synchronous: callbacks/context/borrowed buffers не сохраняются после возврата.
// Успех не публикует Ready: Go ещё проверяет версии, Sync и manifest artifacts.
ue_lex_status ue_lex_run(const ue_lex_request *request, const ue_lex_callbacks *callbacks,
                         ue_lex_result *result) UE_LEX_NOEXCEPT;
ue_lex_status ue_lex_config_counts(uint32_t language, uint32_t *properties,
                                   uint32_t *wordlists) UE_LEX_NOEXCEPT;
// kind: 1 property name, 2 value, 3 wordlist. Копирование в caller-owned buffer.
ue_lex_status ue_lex_config_entry(uint32_t language, uint32_t kind, uint32_t index, uint8_t *out,
                                  uint32_t capacity, uint32_t *written) UE_LEX_NOEXCEPT;
#ifdef __cplusplus
}
#endif
#endif
