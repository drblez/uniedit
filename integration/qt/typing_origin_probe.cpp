// go:build integration
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QEvent>
#include <QImage>
#include <QPixmap>
#include <QPointer>
#include <QScreen>
#include <QScrollBar>
#include <QStyleFactory>
#include <QTimer>
#include <algorithm>
#include <array>
#include <atomic>
#include <limits>

namespace {
/** Числовые результаты; виджеты и пиксели читаются только на GUI-потоке. */
std::array<std::atomic<int64_t>, 11> originFields{};
QPointer<QObject> originWatch;
/** Находит показанную вкладку тестового сеанса по handle. */
ScintillaEditBase *originView(uint64_t handle) {
  for (auto *widget : QApplication::allWidgets())
    if (widget->objectName() == QStringLiteral("uniedit-editor-%1").arg(handle))
      return qobject_cast<ScintillaEditBase *>(widget);
  return nullptr;
}
/** Наблюдает геометрию каждого Paint и фактический raster статичной первой
 * строки. */
class OriginWatch final : public QObject {
  ScintillaEditBase *view_;
  QPoint baseViewport_;
  sptr_t baseTextX_, baseScroll_;
  int minPixel_ = std::numeric_limits<int>::max(), maxPixel_ = -1;
  int minRight_ = std::numeric_limits<int>::max(), maxRight_ = -1;
  /** Сравнивает текстовый origin с кадром до начала набора. */
  void geometry() {
    const auto point = view_->viewport()->mapTo(view_->window(), QPoint());
    const auto text = view_->send(SCI_POINTXFROMPOSITION, 0, 0);
    const auto scroll = view_->send(SCI_GETXOFFSET);
    originFields[1].store(
        std::max(originFields[1].load(),
                 int64_t(std::abs(point.x() - baseViewport_.x()))));
    originFields[2].store(
        std::max(originFields[2].load(), int64_t(std::abs(text - baseTextX_))));
    originFields[3].store(std::max(originFields[3].load(),
                                   int64_t(std::abs(scroll - baseScroll_))));
  }
  /** Считывает собственное HWND после Paint без принудительной перерисовки.
   * Статичный ASCII-префикс первой строки не содержит пользовательских данных.
   */
  void raster() {
#ifdef Q_OS_WIN
    const auto point = view_->viewport()->mapTo(view_->window(), QPoint());
    const auto height = int(view_->send(SCI_TEXTHEIGHT, 0));
    const auto pix = view_->screen()->grabWindow(
        view_->window()->winId(), point.x(), point.y(),
        std::min(200, view_->viewport()->width()), height);
    if (pix.isNull()) {
      originFields[6]++;
      return;
    }
    const auto image = pix.toImage();
    int first = image.width(), last = -1;
    // Яркий зелёный текста отличается от тёмной колонки номеров/фона.
    for (int y = 0; y < image.height(); ++y)
      for (int x = 0; x < image.width(); ++x) {
        const auto rgb = image.pixelColor(x, y);
        if (rgb.green() > 200 && rgb.red() < 160 && rgb.blue() < 160) {
          first = std::min(first, x);
          last = std::max(last, x);
        }
      }
    if (first == image.width()) {
      originFields[6]++;
      return;
    }
    minPixel_ = std::min(minPixel_, first);
    maxPixel_ = std::max(maxPixel_, first);
    originFields[4].store(maxPixel_ - minPixel_);
    minRight_ = std::min(minRight_, last);
    maxRight_ = std::max(maxRight_, last);
    originFields[10].store(maxRight_ - minRight_);
    originFields[5]++;
#endif
  }
  bool eventFilter(QObject *, QEvent *event) override {
    if (event->type() == QEvent::Paint) {
      geometry();
      originFields[0]++;
      QTimer::singleShot(0, this, [this] {
        geometry();
        raster();
        originFields[9] = 1;
      });
    }
    return false;
  }

public:
  /** Устанавливает наблюдение после загрузки тестового префикса.
   * @param view Заимствованный показанный Editor; владеет наблюдателем.
   * @return Конструктор; origin и растровые метрики публикуются атомарно. */
  explicit OriginWatch(ScintillaEditBase *view)
      : QObject(view), view_(view),
        baseViewport_(view->viewport()->mapTo(view->window(), QPoint())),
        baseTextX_(view->send(SCI_POINTXFROMPOSITION, 0, 0)),
        baseScroll_(view->send(SCI_GETXOFFSET)) {
    view->viewport()->installEventFilter(this);
    originFields[7].store(qRound(view->devicePixelRatioF() * 1000));
    originFields[8].store(view->send(SCI_GETMARGINWIDTHN, 0));
    view->viewport()->update();
  }
};
} // namespace
/** Включает наблюдение handle на GUI-потоке; возвращает приём запроса, не
 * результат. */
extern "C" int ue_origin_start(uint64_t handle) {
  for (auto &f : originFields)
    f = 0;
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(),
      [=] {
        delete originWatch.data();
        if (auto *view = originView(handle))
          originWatch = new OriginWatch(view);
      },
      Qt::QueuedConnection);
}
/** Возвращает atomic поле: paints, viewport dx, text dx, scroll dx, raster dx,
 * raster samples, missing samples, DPR×1000, margin, ready, right edge dx. */
extern "C" int64_t ue_origin_field(int field) {
  return field >= 0 && field < int(originFields.size())
             ? originFields[size_t(field)].load()
             : -1;
}
/** Удаляет наблюдатель, не изменяя Editor и его viewport. */
extern "C" int ue_origin_stop() {
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(), [] { delete originWatch.data(); },
      Qt::QueuedConnection);
}
/** Проверяет наличие запрошенного style plugin без изменения приложения. */
extern "C" int ue_origin_style_supported(const char *name) {
  return QStyleFactory::keys().contains(QString::fromUtf8(name),
                                        Qt::CaseInsensitive);
}
