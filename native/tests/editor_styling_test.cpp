#include "ScintillaEditBase.h"
#include "big_file_view.h"
#include "editor_styling.h"
#include "scintilla_view.h"
#include <QApplication>
#include <QtEndian>
#include <QtTest/QTest>

/** Проверяет общие семантические роли и style-only без редактирования/undo. */
class EditorStylingTest final : public QObject {
    Q_OBJECT
  private slots:
    /** Full/Windowed и Browse принимают одну и ту же проверенную порцию ролей. */
    void commonRolesDoNotCreateEdits() {
        QByteArray theme(13 * 8, char(0));
        for (int i = 0; i < 13; i++)
            qToLittleEndian<quint32>(0x102030 + i, theme.data() + i * 8);
        uniedit::StylePalette palette;
        QCOMPARE(uniedit::decodePalette(theme, palette), UE_OK);
        const QByteArray text("{\"a\":42}\n");
        const QByteArray roles = QByteArray::fromHex("050202020503030500");
        QCOMPARE(roles.size(), text.size());
        for (const auto mode : {UE_FULL, UE_WINDOWED}) {
            int edits = 0;
            uniedit::NativeEventChannel channel;
            channel.sendEvent = [&](ue_event) {
                edits++;
                return UE_OK;
            };
            uniedit::NativeController controller(channel);
            ue_request request{};
            ue_event reply{};
            request.kind = UE_CMD_CREATE_EDITOR;
            request.flags = mode;
            request.document_id = 1;
            request.expected_revision = 1;
            request.window_generation = 1;
            request.arg0 = 1;
            QCOMPARE(controller.execute(request, {}, reply), UE_OK);
            request.view_handle = reply.view_handle;
            request.kind = UE_CMD_BEGIN_PROJECTION;
            request.window_generation = 2;
            request.arg1 = text.size();
            QCOMPARE(controller.execute(request, {}, reply), UE_OK);
            request.kind = UE_CMD_APPEND_PROJECTION;
            request.flags = 0;
            request.arg0 = 0;
            QCOMPARE(controller.execute(request, text, reply), UE_OK);
            request.kind = UE_CMD_FINISH_PROJECTION;
            QCOMPARE(controller.execute(request, {}, reply), UE_OK);
            request.kind = UE_CMD_STYLE_PALETTE;
            request.arg0 = 0;
            request.arg1 = 0;
            QCOMPARE(controller.execute(request, theme, reply), UE_OK);
            request.kind = UE_CMD_STYLE_ROLES;
            QCOMPARE(controller.execute(request, roles, reply), UE_OK);
            ScintillaEditBase *editor = nullptr;
            for (auto *widget : QApplication::allWidgets())
                if (widget->objectName() ==
                    QStringLiteral("uniedit-editor-%1").arg(request.view_handle))
                    editor = qobject_cast<ScintillaEditBase *>(widget);
            QVERIFY(editor);
            for (qsizetype i = 0; i < roles.size(); i++)
                QCOMPARE(editor->send(SCI_GETSTYLEAT, i), sptr_t(uint8_t(roles[i])));
            QCOMPARE(editor->send(SCI_GETLENGTH), sptr_t(text.size()));
            QCOMPARE(editor->send(SCI_CANUNDO), sptr_t(0));
            QCOMPARE(edits, 0);
            QByteArray invalid(1, char(13));
            QCOMPARE(controller.execute(request, invalid, reply), UE_INVALID);
            QCOMPARE(edits, 0);
            request.kind = UE_CMD_STYLE_PALETTE;
            request.arg1 = 6;
            QCOMPARE(controller.execute(request, theme, reply), UE_OK);
            request.kind = UE_CMD_STYLE_ROLES;
            request.arg1 = 4;
            QCOMPARE(controller.execute(request, roles, reply), UE_STALE_REVISION);
            QCOMPARE(editor->send(SCI_GETSTYLEAT, 1), sptr_t(0));
            request.arg1 = 6;
            QCOMPARE(controller.execute(request, roles, reply), UE_OK);
        }
        uniedit::BigFileView browse([](ue_event) { return UE_OK; });
        browse.beginPage();
        QCOMPARE(browse.appendFragment(1, 0, 0, text), UE_OK);
        QCOMPARE(browse.finishPage(), UE_OK);
        QCOMPARE(browse.applyPalette(palette), UE_OK);
        QCOMPARE(browse.applyRoles(0, roles), UE_OK);
        for (qsizetype i = 0; i < roles.size(); i++)
            QCOMPARE(browse.roleAt(i), uint8_t(roles[i]));
        QCOMPARE(browse.textLength(), uint64_t(text.size()));
    }
    /** Неполная/неизвестная палитра отвергается до публикации. */
    void invalidPaletteIsAtomic() {
        uniedit::StylePalette palette;
        palette.colors.fill(0x123456);
        QByteArray data(13 * 8, char(0));
        data[12 * 8 + 4] = char(128);
        QCOMPARE(uniedit::decodePalette(data, palette), UE_INVALID);
        for (auto rgb : palette.colors)
            QCOMPARE(rgb, uint32_t(0x123456));
    }
};
QTEST_MAIN(EditorStylingTest)
#include "editor_styling_test.moc"
