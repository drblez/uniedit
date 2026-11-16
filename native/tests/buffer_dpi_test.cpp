#include "PlatQt.h"
#include "terminal_theme.h"
#include <QApplication>
#include <QPixmap>
#include <QWidget>
#include <QtTest/QTest>

namespace {
class ReferenceWidget final : public QWidget {
    int dpi_;
protected:
    int metric(PaintDeviceMetric value) const override {
        if (value == PdmDpiX || value == PdmDpiY) return dpi_;
        return QWidget::metric(value);
    }
public:
    explicit ReferenceWidget(int dpi) : dpi_(dpi) {}
};
}

class BufferDpiTest final : public QObject {
    Q_OBJECT
private slots:
    void copyKeepsPixelsOutsideRequestedArea() {
        using namespace Scintilla::Internal;
        SurfaceImpl destination(8, 8, SurfaceMode{}, 0);
        SurfaceImpl source(8, 8, SurfaceMode{}, 0);
        auto *target = static_cast<QPixmap *>(destination.GetPaintDevice());
        target->fill(Qt::black);
        static_cast<QPixmap *>(source.GetPaintDevice())->fill(Qt::red);
        destination.Copy(PRectangle(2, 2, 4, 4), Point(0, 0), source);
        destination.FlushDrawing();
        const auto image = target->toImage();
        for (int y = 0; y < 8; ++y)
            for (int x = 0; x < 8; ++x)
                QCOMPARE(image.pixelColor(x, y), QColor(x >= 2 && x < 4 && y >= 2 && y < 4 ? Qt::red : Qt::black));
    }

    void bufferKeepsWindowFontMetrics() {
        using namespace Scintilla;
        using namespace Scintilla::Internal;
        uniedit::applyTerminalTheme(*qApp);
        const auto family = uniedit::terminalFont().family().toUtf8();
        const FontParameters parameters(family.constData(), 48, FontWeight::Normal, false,
            FontQuality::QualityDefault, Technology::Default, CharacterSet::Default,
            localeNameDefault, FontStretch::Normal);
        const auto font = Font::Allocate(parameters);
        for (const int dpi : {72, 96, 144}) {
            ReferenceWidget reference(dpi);
            auto surface = Surface::Allocate(Technology::Default);
            surface->Init(&reference);
            auto buffer = surface->AllocatePixMap(512, 128);
            QCOMPARE(buffer->LogPixelsY(), dpi);
            QCOMPARE(buffer->WidthText(font.get(), "123456"), surface->WidthText(font.get(), "123456"));
            QCOMPARE(buffer->Ascent(font.get()), surface->Ascent(font.get()));
            QCOMPARE(buffer->Descent(font.get()), surface->Descent(font.get()));
        }
    }
};
QTEST_MAIN(BufferDpiTest)
#include "buffer_dpi_test.moc"
