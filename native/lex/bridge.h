#ifndef UNIEDIT_LEX_BRIDGE_H
#define UNIEDIT_LEX_BRIDGE_H
#include <stdint.h>
#ifdef __cplusplus
#define UE_LEX_NOEXCEPT noexcept
extern "C" {
#else
#define UE_LEX_NOEXCEPT
#endif
/** UE_LEX_ABI_MAJOR=1 задаёт layout. UE_LEX_MAX_PAGE=64 КиБ и
 * UE_LEX_MAX_CACHE=32 МиБ ограничивают рабочую память, не source_bytes. */
enum { UE_LEX_ABI_MAJOR = 1, UE_LEX_MAX_PAGE = 65536, UE_LEX_MAX_CACHE = 32 * 1024 * 1024 };
/** Статусы: OK полный Lex/Fold, INVALID параметры, CANCELLED контекст,
 * STALE версия, IO callback отказ, RESOURCE RAM, NEEDS_CONTIGUOUS требует
 * недоступный contiguous input, FAILURE исключение, UNSUPPORTED язык/возможность. */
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
/** Встроенные лексеры; пути внешних модулей не принимаются. */
typedef enum ue_lex_language {
    UE_LEX_JSON = 1, UE_LEX_XML = 2,
    UE_LEX_CPP = 3,
    UE_LEX_GO = 4,
    UE_LEX_PYTHON = 5,
    UE_LEX_JAVASCRIPT = 6,
    UE_LEX_SQL = 7,
    UE_LEX_SHELL = 8,
    UE_LEX_HTML = 9,
    UE_LEX_CSS = 10,
    UE_LEX_YAML = 11,
    UE_LEX_MARKDOWN = 12,
    UE_LEX_INI = 13,
    UE_LEX_MAKEFILE = 14,
    UE_LEX_DIFF = 15,
    UE_LEX_RUST = 16,
    UE_LEX_JAVA = 17,
    UE_LEX_CSHARP = 18
} ue_lex_language;
/** SOURCE=0 readonly bytes; STYLES=1 byte styles, LINES=2 line starts,
 * STATES=3 line states и FOLDS=4 fold levels — отдельные производные потоки. */
typedef enum ue_lex_stream {
    UE_LEX_SOURCE = 0,
    UE_LEX_STYLES = 1,
    UE_LEX_LINES = 2,
    UE_LEX_STATES = 3,
    UE_LEX_FOLDS = 4
} ue_lex_stream;
/** Синхронное чтение одной страницы; buffers не удерживаются после callback.
 * @param context Opaque caller context; Go адаптер передаёт cgo.Handle, не Go pointer.
 * @param stream Закрытый ue_lex_stream. @param offset Byte offset потока.
 * @param out Caller-owned буфер length bytes. @param length Не больше 64 КиБ.
 * @param read Обязательный результат числа прочитанных bytes.
 * @return ue_lex_status; ошибка не выдаётся за успешную полную страницу. */
typedef uint32_t (*ue_lex_read_fn)(uint64_t context, uint32_t stream, uint64_t offset, uint8_t *out,
                                   uint32_t length, uint64_t *read);
/** Синхронная запись производной порции без права менять SOURCE.
 * @param context Заимствованный opaque caller context. @param stream Derived поток.
 * @param offset Byte offset. @param bytes Заимствованные bytes до возврата.
 * @param length Не больше 64 КиБ. @return ue_lex_status; short write является отказом. */
typedef uint32_t (*ue_lex_write_fn)(uint64_t context, uint32_t stream, uint64_t offset, const uint8_t *bytes,
                                    uint32_t length);
/** Проверяет отмену и ту же immutable source/root версию.
 * @param context Заимствованный opaque caller context.
 * @return UE_LEX_OK либо status отмены/stale/ошибки; без публикации Ready. */
typedef uint32_t (*ue_lex_check_fn)(uint64_t context);
/** Caller-owned callbacks: size/major подтверждают layout, context — opaque
 * token; read/write/check обязательны и не сохраняются после ue_lex_run. */
typedef struct ue_lex_callbacks {
    uint32_t size, major;
    uint64_t context;
    ue_lex_read_fn read;
    ue_lex_write_fn write;
    ue_lex_check_fn check;
} ue_lex_callbacks;
/** Frozen запрос: size/major — layout, language — встроенный лексер, page_bytes 1..64 КиБ;
 * operation_id/generation_id ненулевые, source_bytes — uint64 длина источника,
 * cache_bytes — заранее допущенный bounded credit не больше 32 МиБ. */
typedef struct ue_lex_request {
    uint32_t size, major, language, page_bytes;
    uint64_t operation_id, generation_id, source_bytes, cache_bytes;
} ue_lex_request;
/** Caller-owned результат: size/major/status/reserved — layout/исход/ноль.
 * operation_id/generation_id повторяют запрос; lines — число строк≥1,
 * style_bytes=source_bytes, state_bytes/fold_bytes=(lines+1)*4,
 * peak_cache_bytes не превышает допуск. Успех не является Ready manifest. */
typedef struct ue_lex_result {
    uint32_t size, major, status, reserved;
    uint64_t operation_id, generation_id, lines, style_bytes, state_bytes, fold_bytes, peak_cache_bytes;
} ue_lex_result;
// Synchronous: callbacks/context/borrowed buffers не сохраняются после возврата.
// Успех не публикует Ready: Go ещё проверяет версии, Sync и manifest artifacts.
/** Выполняет свежий Lex(0,length,0), затем Fold в одной синхронной операции.
 * @param request Заимствованный проверенный запрос с admission RAM.
 * @param callbacks Заимствованные callbacks/context, buffers живут лишь на время вызова.
 * @param result Caller-owned результат с size/major; проверяет caller перед Ready.
 * @return ue_lex_status; C++ исключения не пересекают ABI. Parent worker watchdog
 * ограничивает непрерываемый вызов, Sync/версии/manifest выполняет Go owner. */
ue_lex_status ue_lex_run(const ue_lex_request *request, const ue_lex_callbacks *callbacks,
                         ue_lex_result *result) UE_LEX_NOEXCEPT;
/** Возвращает размеры закрытой compile-time конфигурации, без plugins.
 * @param language Значение ue_lex_language. @param properties Выход числа свойств.
 * @param wordlists Выход числа словарей. @return UE_LEX_OK либо INVALID/UNSUPPORTED/ошибка. */
ue_lex_status ue_lex_config_counts(uint32_t language, uint32_t *properties,
                                   uint32_t *wordlists) UE_LEX_NOEXCEPT;
// kind: 1 property name, 2 value, 3 wordlist. Копирование в caller-owned buffer.
/** Копирует одну запись whitelist в caller-owned память.
 * @param language Значение ue_lex_language. @param kind 1 имя свойства, 2 значение, 3 словарь.
 * @param index Номер записи с нуля. @param out Выходной буфер capacity bytes.
 * @param capacity Размер буфера. @param written Результат числа bytes.
 * @return UE_LEX_OK либо INVALID/RESOURCE/UNSUPPORTED; borrowed указатель не возвращается. */
ue_lex_status ue_lex_config_entry(uint32_t language, uint32_t kind, uint32_t index, uint8_t *out,
                                  uint32_t capacity, uint32_t *written) UE_LEX_NOEXCEPT;
#ifdef __cplusplus
}
#endif
#endif
