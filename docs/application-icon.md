# Значок UniEdit

Исходник находится в `native/ui/icons/uniedit.svg`. PNG входит в ресурсы Qt,
ICO — в исполняемый файл Windows и установщик. ICO содержит размеры
16, 20, 24, 32, 40, 48, 64, 128 и 256 пикселей.

Установите `rsvg-convert` из librsvg и выполните команду.

```sh
python3 scripts/make-app-icons.py
```

Обычная сборка использует PNG и ICO из репозитория.
