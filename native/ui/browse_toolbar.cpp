#include "browse_toolbar.h"
#include <QAction>
#include <QHBoxLayout>
#include <QToolButton>
namespace uniedit {
BrowseToolbar::BrowseToolbar(QWidget *parent,QAction *open,QAction *follow,QAction *scroll,QAction *edit):QWidget(parent){
    setObjectName(QStringLiteral("browse-toolbar"));
    auto *layout=new QHBoxLayout(this);
    layout->setContentsMargins(0,0,0,0);
    for(auto *action:{open,follow,scroll,edit}){
        auto *button=new QToolButton(this);
        button->setDefaultAction(action);
        button->setToolButtonStyle(Qt::ToolButtonTextOnly);
        layout->addWidget(button);
    }
}
} // namespace uniedit
