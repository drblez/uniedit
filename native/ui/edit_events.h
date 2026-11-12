#ifndef UNIEDIT_EDIT_EVENTS_H
#define UNIEDIT_EDIT_EVENTS_H
#include "ScintillaEditBase.h"
#include "scintilla_view.h"
#include <QString>
#include <QTimer>

namespace uniedit {
// Протокол Begin(LE start/end/group), Data(offset, owned UTF-8), End(total).
// Каждый native event имеет собственные seq/revision/generation. Total не лимит.
class EditEvents final : public QObject {
  public:
/** Создаёт producer одного proposal.
 * @param editor Заимствованный виджет, становится QObject parent.
 * @param document Живая привязка root/revision/window на GUI-потоке.
 * @param channel Ограниченная очередь и кредиты одного ввода. */
    EditEvents(ScintillaEditBase *editor, NativeDocument &document, NativeEventChannel channel);
/** Останавливает таймер и освобождает owned payload/кредиты; I/O не выполняет. */
    ~EditEvents() override;
/** Резервирует события до предварительной Scintilla мутации.
 * @param origin Источник Keyboard (1) либо IME (2), независимо от способа доставки.
 * @return true при допуске; false оставляет ввод запрещённым без нового proposal. */
    bool beginCapture(uint32_t origin = 1);
/** Проверяет допуск bounded preview за единственной in-flight правкой.
 * @param origin Keyboard (1) либо IME (2) первого ввода в preview.
 * @param upper Верхняя оценка дополнительных UTF-8 bytes до native мутации.
 * @return true, если текст можно показать, сохранив delta до следующего ACK. */
    bool beginPreview(uint32_t origin, size_t upper);
/** Публикует уже показанный preview после подтверждения предыдущей правки.
 * @return true при публикации/no-op; false сохраняет delta для повтора допуска. */
    bool flushPreview();
/** Подтверждает прежний producer, сохраняя ещё не опубликованный preview. */
    void acknowledge() noexcept;
/** @return Длина проекции in-flight правки, без последующего preview. */
    uint64_t expectedLength() const { return inFlightLength_; }
/** Закрывает захват и отправляет Begin/Data/End.
 * @param outcome Безопасный результат native мутации; ошибка требует восстановления проекции. */
    void finishCapture(ue_status outcome = UE_OK) noexcept;
/** Готовит потоковую вставку без полной UTF-8 копии.
 * @param text Owned/implicit-shared UTF-16 ввод, lifetime переносится в producer.
 * @param origin Закрытый источник Keyboard/IME/Paste/Delete.
 * @return true при приёме/no-op; false при отсутствии кредита/ресурса. */
    bool proposeText(QString text, uint32_t origin);
/** Готовит потоковую вставку байтов проекции, включая недопустимые единицы.
 * @param bytes Owned/implicit-shared байты проекции из собственного формата clipboard.
 * @param origin Закрытый источник Paste.
 * @return true при приёме/no-op; false при отсутствии кредита/ресурса. */
    bool proposeBytes(QByteArray bytes, uint32_t origin);
/** @return Разрешён ли новый ввод при текущих binding/проекции/кредитах. */
    bool ready() const;
/** Отменяет только native producer, освобождая draft/кредиты; не выдаёт Cancel за WAL rollback. */
    void abortProduction() noexcept;
    /**
     * Возвращает единственный кредит streaming Data после записи Go.
     * @param seq Номер действующего proposal.
     * @param offset Полная подтверждённая длина UTF-8 после этой порции.
     * @return UE_OK либо UE_STALE_REVISION при повторном/чужом подтверждении.
     */
    ue_status dataDone(uint64_t seq, uint64_t offset);

  private:
/** document_/editor_/channel_ заимствуют привязку/виджет и владеют очередью callback.
 * Остальные поля хранят таймер, кредиты, диапазон/seq, исход, owned metadata,
 * ограниченный insertion и потоковый UTF-16 source с текущим offset. */
    NativeDocument &document_;
    ScintillaEditBase *editor_;
    NativeEventChannel channel_;
    QTimer timer_;
    size_t reserved_ = 0;
    bool capturing_ = false, hasRange_ = false, producing_ = false;
    /** awaitingData_ ограничивает непоглощённые Data одним frame; editCredit_ — общим proposal. */
    bool awaitingData_ = false, editCredit_ = false;
    uint64_t start_ = 0, end_ = 0, offset_ = 0;
    /** selectionSerial_ фиксирует пользовательский intent именно начала proposal. */
    uint64_t selectionSerial_ = 0;
    uint32_t origin_ = 1;
    ue_status failure_ = UE_OK;
    ue_handle metadata_ = 0;
    QByteArray insertion_;
    QString source_;
    /** bytes_ заменяет source_, когда вставляются байты проекции без перекодирования. */
    QByteArray bytes_;
    bool rawSource_ = false;
    /** Preview ограничен одним дополнительным delta ≤256 КиБ. Публикация ждёт
     * ACK, показ текста не ждёт диска. На отказе исходные callbacks переигрываются. */
    bool previewActive_ = false, previewing_ = false;
    size_t previewUpper_ = 0;
    uint64_t inFlightLength_ = 0;
    /** afterAck_ разрешает показ preview между ACCEPT и завершающим SetInput:
     * задержка Go/GC в этом промежутке не должна останавливать набор. */
    bool afterAck_ = false;
    qsizetype sourceOffset_ = 0;
/** Публикует Begin общего proposal; источник данных уже назначен. */
    bool beginProposal(bool empty, uint32_t origin);
/** Формирует следующую порцию UTF-8 источника и сдвигает sourceOffset_. */
    QByteArray nextChunk();
/** Собирает только пользовательские Scintilla сигналы в предварительный bounded delta. */
    void modified(Scintilla::ModificationFlags type, Scintilla::Position position,
                  Scintilla::Position length, const QByteArray &text) noexcept;
/** Резервирует общий edit credit и необходимое число numeric событий до мутации. */
    bool acquire(size_t count, bool preserve = false);
/** Проверяет binding/очередь до нового proposal, без учёта сохранённого preview. */
    bool canDispatch() const;
/** Формирует numeric событие с текущим document/revision/generation/selection intent. */
    ue_event makeEvent(uint32_t kind) const;
/** Потребляет один reserved credit, передавая ownership payload лишь успешной очереди. */
    bool publish(ue_event event);
/** Создаёт owned LE start/end/group payload до публикации Begin. */
    bool makeMetadata();
/** Отправляет одну порцию UTF-8, не разрывая surrogate pair, и ждёт DataDone. */
    void pump() noexcept;
/** Отправляет End и запрещает ввод до подтверждения либо восстановления Go. */
    void complete(ue_status status) noexcept;
/** Возвращает только ранее зарезервированные numeric кредиты. */
    void release(size_t count) noexcept;
};
} // namespace uniedit
#endif
