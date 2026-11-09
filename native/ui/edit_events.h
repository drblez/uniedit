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
    EditEvents(ScintillaEditBase *editor, NativeDocument &document, NativeEventChannel channel);
    ~EditEvents() override;
    bool beginCapture();
    void finishCapture(ue_status outcome = UE_OK) noexcept;
    bool proposeText(QString text, uint32_t origin);
    bool ready() const;
    void abortProduction() noexcept;
    /**
     * Возвращает единственный кредит streaming Data после записи Go.
     * @param seq Номер действующего proposal.
     * @param offset Полная подтверждённая длина UTF-8 после этой порции.
     * @return UE_OK либо UE_STALE_REVISION при повторном/чужом подтверждении.
     */
    ue_status dataDone(uint64_t seq, uint64_t offset);

  private:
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
    qsizetype sourceOffset_ = 0;
    void modified(Scintilla::ModificationFlags type, Scintilla::Position position,
                  Scintilla::Position length, const QByteArray &text) noexcept;
    bool acquire(size_t count);
    ue_event makeEvent(uint32_t kind) const;
    bool publish(ue_event event);
    bool makeMetadata();
    void pump() noexcept;
    void complete(ue_status status) noexcept;
    void release(size_t count) noexcept;
};
} // namespace uniedit
#endif
