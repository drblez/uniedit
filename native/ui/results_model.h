#ifndef UNIEDIT_RESULTS_MODEL_H
#define UNIEDIT_RESULTS_MODEL_H
#include "scintilla_view.h"
#include <QAbstractTableModel>
#include <QTimer>
#include <cstdint>
#include <list>
#include <map>
#include <optional>
#include <vector>

namespace uniedit {
/** Metadata набора; все uint64 передаются без преобразования в double. */
struct ResultsState {
    /** Identity/sequence защищают поздние страницы и повторные запуски. */
    uint64_t id = 0, generation = 0, sequence = 0;
    /** Полные дисковые счётчики; размер native cache от них не зависит. */
    uint64_t rows = 0, matches = 0, sources = 0, skips = 0;
    /** Completeness 1..6 и actuality 1..2 независимы. */
    uint8_t completeness = 0, actuality = 0;
    /** Пользовательский заголовок; UTF-8 проверяется до создания QString. */
    QString title;
};

/** Проверяет LE schema 1 metadata до изменения модели.
 * @param payload Заимствованные bytes одного transport frame.
 * @param state Получает полностью проверенное значение только при успехе.
 * @return UE_OK либо invalid/resource; файлового I/O нет. */
ue_status decodeResultsState(const QByteArray &payload, ResultsState &state);

/** Виртуальная таблица: максимум 4096 видимых ordinals и 1 МиБ preview cache.
 * Полные строки, ranges и список всех items остаются в Go/дисковом store. */
class ResultsModel final : public QAbstractTableModel {
  public:
    /** @param sink Ограниченная очередь page/navigation requests без файлового I/O.
     * @param parent QObject владелец модели; callbacks исполняются на GUI-потоке. */
    explicit ResultsModel(NativeEventSink sink, QObject *parent = nullptr);
    /** @param parent Дочерние индексы отсутствуют.
     * @return Размер текущего bounded окна, независимо от полного uint64 Rows. */
    int rowCount(const QModelIndex &parent = QModelIndex()) const override;
    /** @param parent Не используется для плоской таблицы.
     * @return Три колонки: источник, исходная строка, preview. */
    int columnCount(const QModelIndex &parent = QModelIndex()) const override;
    /** @param index Локальная позиция bounded окна.
     * @param role Qt display/font/user role; cache miss только ставит async request.
     * @return Копия bounded metadata либо пустой QVariant до получения страницы. */
    QVariant data(const QModelIndex &index, int role = Qt::DisplayRole) const override;
    /** @param section Номер колонки; @param orientation Направление заголовка.
     * @param role Qt роль. @return Русский заголовок либо пустое значение. */
    QVariant headerData(int section, Qt::Orientation orientation, int role) const override;
    /** @param state Новая metadata того же ID/generation с монотонной sequence.
     * @return UE_OK либо stale/invalid; уже показанный immutable preview сохраняется. */
    ue_status applyState(const ResultsState &state);
    /** @param payload Полная LE preview page schema 1.
     * @return UE_OK либо stale/invalid/resource; ошибочная порция не меняет cache. */
    ue_status applyPage(const QByteArray &payload);
    /** @param first Глобальный ordinal нового bounded окна с нуля.
     * Запрашивает страницу; прежнее окно сохраняется до готовности нового. */
    void requestWindow(uint64_t first);
    /** @return Текущая immutable metadata набора. */
    const ResultsState &state() const noexcept { return state_; }
    /** @return Глобальное начало показанного окна, с нуля. */
    uint64_t firstRow() const noexcept { return first_; }
    /** @return Учтённый размер resident preview cache, не число результатов. */
    uint64_t cacheBytes() const noexcept { return cacheBytes_; }
    /** @param index Локальная строка; @return UTF-16 spans для QTextLayout preview. */
    QList<QPair<int, int>> highlights(const QModelIndex &index) const;
    /** @param index Локальная строка; @return UTF-16 диапазоны мнемоник и блоков xHH
     * preview, которые рисуются инвертированными, как представления Scintilla. */
    QList<QPair<int, int>> blobs(const QModelIndex &index) const;

  private:
    /** Row хранит только экранный текст; QString implicit sharing не хранит Go pointers.
     * text preview строит byte_display, blobs — его инвертированные диапазоны. */
    struct Row {
        uint64_t ordinal = 0, source = 0, line = 0, matches = 0;
        QString sourceName, text;
        QList<QPair<int, int>> spans, blobs;
        bool truncated = false;
    };
    /** Page владеет bounded decoded rows и оценкой RAM с запасом на контейнеры. */
    struct Page { std::vector<Row> rows; uint64_t cost = 0; };
    /** Identity/окно/cache принадлежат только GUI-потоку. */
    ResultsState state_;
    uint64_t first_ = 0, cacheBytes_ = 0;
    std::map<uint64_t, Page> pages_;
    std::list<uint64_t> fifo_;
    /** Pending не создаёт неограниченную очередь при повторном paint. */
    mutable std::optional<uint64_t> pending_;
    mutable bool sent_ = false;
    std::optional<uint64_t> nextWindow_;
    NativeEventSink sink_;
    QTimer retry_;
    /** Возвращает только заимствованную строку текущего cache, без I/O. */
    const Row *find(uint64_t ordinal) const;
    /** Повторяет недоставленный bounded page request при backpressure. */
    void sendPending() const;
    /** Запрашивает cache page, если другого pending запроса нет. */
    void request(uint64_t first) const;
};
} // namespace uniedit
#endif
