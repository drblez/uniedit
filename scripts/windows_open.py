"""Проверяет Open with через Windows Shell и повторный запуск установленного exe."""

from __future__ import annotations

import ctypes
from ctypes import wintypes as w
from contextlib import ExitStack
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

from windows_typing import _WindowsInput, _cleanup_process, _wait_saved


class _ShellProcess:
    """Владеет handle процесса, созданного ShellExecuteExW, и его ожиданием."""

    def __init__(self, executable: Path, path: Path, directory: Path):
        """Запускает executable с единственным quoted Unicode path из чужого cwd."""
        class Info(ctypes.Structure):
            """SHELLEXECUTEINFOW с естественным выравниванием Win64."""
            _fields_ = [("size", w.DWORD), ("mask", w.ULONG), ("window", w.HWND),
                        ("verb", w.LPCWSTR), ("file", w.LPCWSTR), ("parameters", w.LPCWSTR),
                        ("directory", w.LPCWSTR), ("show", ctypes.c_int), ("instance", w.HINSTANCE),
                        ("idlist", w.LPVOID), ("class_name", w.LPCWSTR), ("class_key", w.HKEY),
                        ("hotkey", w.DWORD), ("monitor", w.HANDLE), ("process", w.HANDLE)]
        shell = ctypes.WinDLL("shell32", use_last_error=True)
        shell.ShellExecuteExW.argtypes = [ctypes.POINTER(Info)]
        shell.ShellExecuteExW.restype = w.BOOL
        self.kernel = ctypes.WinDLL("kernel32", use_last_error=True)
        self.kernel.GetProcessId.argtypes = [w.HANDLE]
        self.kernel.GetProcessId.restype = w.DWORD
        self.kernel.GetExitCodeProcess.argtypes = [w.HANDLE, ctypes.POINTER(w.DWORD)]
        self.kernel.WaitForSingleObject.argtypes = [w.HANDLE, w.DWORD]
        self.kernel.CloseHandle.argtypes = [w.HANDLE]
        # NOASYNC: у Python нет Windows message loop. NOCLOSEPROCESS оставляет
        # собственный process handle для проверки exit и точного cleanup.
        info = Info(size=ctypes.sizeof(Info), mask=0x40 | 0x100 | 0x400,
                    verb="open", file=str(executable), parameters=subprocess.list2cmdline([str(path)]),
                    directory=str(directory), show=1)
        if not shell.ShellExecuteExW(ctypes.byref(info)) or not info.process:
            raise ctypes.WinError(ctypes.get_last_error())
        self.handle = info.process
        self.pid = self.kernel.GetProcessId(self.handle)
        if not self.pid:
            self.close()
            raise ctypes.WinError(ctypes.get_last_error())

    def poll(self) -> int | None:
        """Возвращает реальный exit code либо None для своего running процесса."""
        code = w.DWORD()
        if not self.kernel.GetExitCodeProcess(self.handle, ctypes.byref(code)):
            raise ctypes.WinError(ctypes.get_last_error())
        return None if code.value == 259 else code.value

    def wait(self, timeout: float) -> int:
        """Ожидает завершение своего handle; timeout не выдаёт успех."""
        result = self.kernel.WaitForSingleObject(self.handle, int(timeout * 1000))
        if result == 258:
            raise subprocess.TimeoutExpired("ShellExecuteEx/UniEdit", timeout)
        if result != 0:
            raise ctypes.WinError(ctypes.get_last_error())
        return self.poll()

    def close(self) -> None:
        """Закрывает owned handle после завершения/cleanup процесса."""
        if self.handle:
            self.kernel.CloseHandle(self.handle)
            self.handle = None


def check_open(binary: Path, reports: Path) -> bool:
    """Проверяет реальный exe через Windows Shell без тестовых API редактора.

    Args:
        binary: Каталог установленного exe/runtime.
        reports: Каталог JSON и синтетических логов тестового профиля.
    Returns:
        True только после cold/warm открытия Unicode-путей, сохранения dirty
        вкладки, отдельного запуска с ожиданием и штатного повторного старта.
    """
    reports.mkdir(parents=True, exist_ok=True)
    report = {"status": "FAIL", "scope": "installed-windows-shell-open", "delivery": "ShellExecuteExW/Open with"}
    original_env = os.environ.copy()
    driver = None
    try:
        if os.name != "nt" or "WINEPREFIX" in os.environ:
            raise ValueError("Нужен нативный Windows desktop")
        with tempfile.TemporaryDirectory(prefix="uniedit-shell-") as temporary, ExitStack() as cleanup:
            # ShellExecuteEx использует COM; у теста нет своего message loop.
            ole = ctypes.WinDLL("ole32", use_last_error=True)
            ole.CoInitializeEx.argtypes = [w.LPVOID, w.DWORD]
            ole.CoInitializeEx.restype = w.LONG
            initialized = ole.CoInitializeEx(None, 0x2 | 0x4)
            if initialized in (0, 1):
                cleanup.callback(ole.CoUninitialize)
            elif initialized != -2147417850:  # RPC_E_CHANGED_MODE: COM уже активен.
                raise OSError("Не удалось инициализировать COM для ShellExecuteEx")
            base = Path(temporary)
            system = Path(os.environ.get("SystemRoot", r"C:\Windows"))
            first, second = base / "первый журнал с пробелами.log", base / "второй журнал только чтение.log"
            first.write_text("Первый журнал", encoding="utf-8")
            second.write_text("Второй журнал", encoding="utf-8")
            second.chmod(0o400)
            cleanup.callback(second.chmod, 0o600)
            os.environ.update(LOCALAPPDATA=str(base / "profile"), QT_QPA_PLATFORM="windows",
                              PATH=os.pathsep.join(map(str, [binary, system / "System32", system])))
            for key in ["QT_PLUGIN_PATH", "QT_QPA_PLATFORM_PLUGIN_PATH", "QT_IM_MODULE"]:
                os.environ.pop(key, None)

            def start(path: Path) -> _ShellProcess:
                """Регистрирует cleanup только созданного тестом process tree."""
                process = _ShellProcess(binary / "uniedit.exe", path, system / "System32")
                cleanup.callback(process.close)
                cleanup.callback(_cleanup_process, process, base, reports)
                return process

            def wait_text(process: _ShellProcess | subprocess.Popen, expected: str) -> _WindowsInput:
                """Ждёт настоящий текст active tab через clipboard собственного HWND."""
                input_driver = _WindowsInput(process.pid)
                deadline = time.monotonic() + 30
                while time.monotonic() < deadline and process.poll() is None:
                    input_driver.window = input_driver.find()
                    if input_driver.window:
                        input_driver.focus()
                        if input_driver.copied(expected, 1):
                            return input_driver
                    time.sleep(.05)
                raise ValueError("Shell запуск не открыл контрольный документ")

            primary = start(first)
            driver = wait_text(primary, "Первый журнал")
            report["cold_unicode_spaces_foreign_cwd"] = "PASS"
            driver.press(0x27)
            driver.text("Я")
            if not driver.copied("Первый журналЯ"):
                raise ValueError("Не удалось создать dirty вкладку")
            secondary = start(second)
            if secondary.wait(35) != 0:
                raise ValueError("Вторичный процесс не передал файл")
            driver = wait_text(primary, "Второй журнал")
            report["warm_handoff"] = "PASS"
            driver.press(0x27)
            driver.text("Я")
            if not driver.copied("Второй журналЯ"):
                raise ValueError("Атрибут файла заблокировал редактирование")
            driver.press(0x5A, True)
            if not driver.copied("Второй журнал"):
                raise ValueError("Отмена изменения не восстановила текст")
            report["readonly_attribute_editable"] = "PASS"
            duplicate = start(first)
            if duplicate.wait(35) != 0:
                raise ValueError("Повторное открытие не передано")
            driver = wait_text(primary, "Первый журналЯ")
            if first.read_text(encoding="utf-8") != "Первый журнал":
                raise ValueError("Dirty текст записан без Save")
            report["duplicate_keeps_dirty"] = "PASS"

            message = base / "сообщение коммита.txt"
            message.write_text("Сообщение", encoding="utf-8")
            waiting = subprocess.Popen([str(binary / "uniedit.exe"), "--wait", "--", message.name], cwd=base)
            cleanup.callback(_cleanup_process, waiting, base, reports)
            driver = wait_text(waiting, "Сообщение")
            driver.press(0x27)
            driver.text("Я")
            if not driver.copied("СообщениеЯ"):
                raise ValueError("Отдельное окно не приняло ввод")
            driver.press(0x53, True)
            _wait_saved(message, "СообщениеЯ".encode())
            if waiting.poll() is not None:
                raise ValueError("Запуск с --wait завершился до закрытия окна")
            driver.user.PostMessageW(driver.window, 0x10, 0, 0)
            if waiting.wait(20) != 0 or primary.poll() is not None:
                raise ValueError("--wait не завершился независимо от обычного окна")
            report["wait_isolated"] = "PASS"
            driver = wait_text(primary, "Первый журналЯ")
            driver.press(0x53, True)
            deadline = time.monotonic() + 10
            while first.read_text(encoding="utf-8") != "Первый журналЯ":
                if time.monotonic() >= deadline:
                    raise ValueError("Save исходной dirty вкладки не завершён")
                time.sleep(.02)
            driver.user.PostMessageW(driver.window, 0x10, 0, 0)
            if primary.wait(20) != 0:
                raise ValueError("Первичный процесс завершился с ошибкой")
            restarted = start(first)
            driver = wait_text(restarted, "Первый журналЯ")
            driver.user.PostMessageW(driver.window, 0x10, 0, 0)
            if restarted.wait(20) != 0:
                raise ValueError("Повторный холодный запуск завершился с ошибкой")
            report.update(status="PASS", restart="PASS", save="PASS", exit="PASS")
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report["reason"] = str(exc)
        if driver is not None:
            report["clipboard_length"] = driver.clipboard_length
    finally:
        os.environ.clear()
        os.environ.update(original_env)
        (reports / "open.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(report, ensure_ascii=False), flush=True)
    return report["status"] == "PASS"
