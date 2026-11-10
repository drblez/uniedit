"""Локальные измерения RSS дерева процессов и задержек UI без сторонних модулей."""

from __future__ import annotations

import ctypes
import math
import os
from pathlib import Path
import platform
import subprocess
import sys
import threading
import time


def percentile(values: list[float], fraction: float) -> float:
    """Вычисляет nearest-rank квантиль без интерполяции.

    Args:
        values: Непустые конечные неотрицательные пробы.
        fraction: Квантиль в (0, 1].
    Returns:
        Элемент отсортированных проб; неверные данные дают ValueError."""
    if not values or not 0 < fraction <= 1 or any(not math.isfinite(v) or v < 0 for v in values):
        raise ValueError("Некорректные пробы задержки")
    ordered = sorted(values)
    return ordered[math.ceil(fraction * len(ordered)) - 1]


def ui_summary(latencies_ms: list[float]) -> dict:
    """Проверяет достаточность UI выборки.

    Args:
        latencies_ms: Минимум 100 фактических задержек в миллисекундах.
    Returns:
        Число проб, p95/max и исходные данные; неверная выборка даёт ValueError."""
    if len(latencies_ms) < 100:
        raise ValueError("Для UI p95 требуются минимум 100 фактических проб")
    return {"samples": len(latencies_ms), "p95_ms": percentile(latencies_ms, 0.95),
            "max_ms": max(latencies_ms), "raw_ms": latencies_ms}


def descendants(root_pid: int, parents: dict[int, int]) -> set[int]:
    """Выделяет процесс и его текущих потомков.

    Args:
        root_pid: Собственный процесс измеряемого приложения.
        parents: Наблюдаемое отображение PID в PPID.
    Returns:
        Множество PID; отсутствующий root даёт ProcessLookupError."""
    if root_pid not in parents:
        raise ProcessLookupError(root_pid)
    found = {root_pid}
    while True:
        children = {pid for pid, parent in parents.items() if parent in found}
        new = children - found
        if not new:
            return found
        found.update(new)


def linux_snapshot(root_pid: int, proc: Path = Path("/proc")) -> dict:
    """Измеряет сумму RSS дерева через proc.

    Args:
        root_pid: Собственный GUI/test driver.
        proc: Корень procfs либо синтетический fixture теста.
    Returns:
        rss_bytes и реально измеренные pids; отсутствие живого RSS не подменяется нулём."""
    parents = {}
    for directory in proc.iterdir():
        if not directory.name.isdecimal():
            continue
        try:
            text = (directory / "stat").read_text()
            # Имя процесса может содержать пробелы и скобки; поля идут после последней ')'.
            fields = text[text.rindex(")") + 2:].split()
            parents[int(directory.name)] = int(fields[1])
        except (FileNotFoundError, ProcessLookupError):
            continue
        except PermissionError:
            if int(directory.name) == root_pid:
                raise
    pids = descendants(root_pid, parents)
    rss = 0
    sampled = []
    for pid in sorted(pids):
        try:
            lines = (proc / str(pid) / "status").read_text().splitlines()
        except (FileNotFoundError, ProcessLookupError):
            if pid == root_pid:
                raise ProcessLookupError(root_pid)
            continue
        value = next((int(line.split()[1]) * 1024 for line in lines if line.startswith("VmRSS:")), None)
        if value is None:
            # Зомби уже не владеет памятью; исчезновение root завершает измерение.
            state = next((line.split()[1] for line in lines if line.startswith("State:")), "")
            exited = state in {"Z", "X", "x"}
            if not exited:
                # exit_mm может освободить адресное пространство раньше перехода
                # task в Z. Проверяем нулевые vsize/RSS в отдельном чтении stat;
                # отсутствие счётчика у живого адресного пространства остаётся ошибкой.
                try:
                    raw_stat = (proc / str(pid) / "stat").read_text()
                    tail = raw_stat[raw_stat.rindex(")") + 2:].split()
                    exited = len(tail) > 21 and int(tail[20]) == 0 and int(tail[21]) == 0
                except (FileNotFoundError, ProcessLookupError):
                    exited = True
            if exited:
                if pid == root_pid:
                    raise ProcessLookupError(root_pid)
                continue
            raise ValueError("ОС не предоставила RSS процесса")
        rss += value
        sampled.append(pid)
    return {"rss_bytes": rss, "pids": sampled}


def windows_snapshot(root_pid: int) -> dict:
    """Измеряет рабочие наборы GUI и потомков Windows.

    Args:
        root_pid: Собственный корневой PID приложения.
    Returns:
        Сумма rss_bytes и pids; ошибки Win32 передаются вызывающему."""
    from ctypes import wintypes

    class Entry(ctypes.Structure):
        """ABI PROCESSENTRY32W: идентичность/родитель процесса и поля Toolhelp32 snapshot."""
        _fields_ = [("size", wintypes.DWORD), ("usage", wintypes.DWORD),
                    ("pid", wintypes.DWORD), ("heap", ctypes.c_size_t),
                    ("module", wintypes.DWORD), ("threads", wintypes.DWORD),
                    ("parent", wintypes.DWORD), ("priority", wintypes.LONG),
                    ("flags", wintypes.DWORD), ("exe", wintypes.WCHAR * 260)]

    class Counters(ctypes.Structure):
        """ABI PROCESS_MEMORY_COUNTERS: working set и счётчики ОС в size_t байтах."""
        _fields_ = [("size", wintypes.DWORD), ("faults", wintypes.DWORD)] + [
            (key, ctypes.c_size_t) for key in ("peak_rss", "rss", "peak_paged", "paged",
                                              "peak_nonpaged", "nonpaged", "pagefile", "peak_pagefile")
        ]

    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    api = ctypes.WinDLL("psapi", use_last_error=True)
    kernel.CreateToolhelp32Snapshot.argtypes = [wintypes.DWORD, wintypes.DWORD]
    kernel.CreateToolhelp32Snapshot.restype = wintypes.HANDLE
    kernel.Process32FirstW.argtypes = kernel.Process32NextW.argtypes = [wintypes.HANDLE, ctypes.POINTER(Entry)]
    kernel.Process32FirstW.restype = kernel.Process32NextW.restype = wintypes.BOOL
    kernel.OpenProcess.argtypes = [wintypes.DWORD, wintypes.BOOL, wintypes.DWORD]
    kernel.OpenProcess.restype = wintypes.HANDLE
    kernel.CloseHandle.argtypes = [wintypes.HANDLE]
    kernel.CloseHandle.restype = wintypes.BOOL
    api.GetProcessMemoryInfo.argtypes = [wintypes.HANDLE, ctypes.POINTER(Counters), wintypes.DWORD]
    api.GetProcessMemoryInfo.restype = wintypes.BOOL
    snapshot = kernel.CreateToolhelp32Snapshot(0x00000002, 0)
    if snapshot == ctypes.c_void_p(-1).value:
        raise ctypes.WinError(ctypes.get_last_error())
    parents = {}
    try:
        entry = Entry()
        entry.size = ctypes.sizeof(entry)
        more = kernel.Process32FirstW(snapshot, ctypes.byref(entry))
        while more:
            parents[entry.pid] = entry.parent
            more = kernel.Process32NextW(snapshot, ctypes.byref(entry))
    finally:
        kernel.CloseHandle(snapshot)
    rss = 0
    sampled = []
    for pid in sorted(descendants(root_pid, parents)):
        handle = kernel.OpenProcess(0x0410, False, pid)
        if not handle:
            raise ctypes.WinError(ctypes.get_last_error())
        try:
            counters = Counters()
            counters.size = ctypes.sizeof(counters)
            if not api.GetProcessMemoryInfo(handle, ctypes.byref(counters), counters.size):
                raise ctypes.WinError(ctypes.get_last_error())
            rss += counters.rss
            sampled.append(pid)
        finally:
            kernel.CloseHandle(handle)
    return {"rss_bytes": rss, "pids": sampled}


def macos_snapshot(root_pid: int) -> dict:
    """Измеряет дерево по ограниченному системному ps.

    Args:
        root_pid: Собственный GUI/test driver.
    Returns:
        Сумма rss_bytes и pids; ошибки ps/разбора не скрываются."""
    rows = subprocess.run(["ps", "-axo", "pid=,ppid=,rss="], check=True, capture_output=True,
                          text=True, timeout=2).stdout.splitlines()
    processes = {}
    for row in rows:
        pid, parent, rss = map(int, row.split())
        processes[pid] = (parent, rss * 1024)
    pids = descendants(root_pid, {pid: values[0] for pid, values in processes.items()})
    return {"rss_bytes": sum(processes[pid][1] for pid in pids), "pids": sorted(pids)}


def sample_tree(root_pid: int) -> dict:
    """Выбирает native измеритель текущей ОС.

    Args:
        root_pid: Положительный собственный PID приложения.
    Returns:
        RSS snapshot; неподдержанная ОС даёт NotImplementedError."""
    if root_pid <= 0:
        raise ValueError("PID должен быть положительным")
    if sys.platform.startswith("linux"):
        return linux_snapshot(root_pid)
    if sys.platform == "win32":
        return windows_snapshot(root_pid)
    if sys.platform == "darwin":
        return macos_snapshot(root_pid)
    raise NotImplementedError("Нет сборщика RSS для этой ОС")


class RssSampler:
    """Владелец единственного потока измерения; stop ожидает его завершения."""

    def __init__(self, application_pid: int, interval_s: float = 0.02):
        """Сохраняет PID и период 0.01–1 с, готовит один ещё не запущенный поток измерения."""
        if not 0.01 <= interval_s <= 1:
            raise ValueError("Период измерения должен быть 0.01–1 с")
        self.pid = application_pid
        self.interval = interval_s
        self.samples = []
        self.errors = []
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._collect, name="uniedit-rss-sampler")

    def _collect(self):
        """Собирает пробы до stop/выхода root; первая ошибка измерения сохраняется как отказ профиля."""
        start = time.monotonic()
        while not self._stop.is_set():
            try:
                self.samples.append({"elapsed_s": time.monotonic() - start, **sample_tree(self.pid)})
            except ProcessLookupError:
                break
            except (OSError, ValueError, NotImplementedError, subprocess.SubprocessError) as exc:
                self.errors.append(type(exc).__name__ + ": " + str(exc))
                break
            self._stop.wait(self.interval)

    def start(self):
        """Запускает единственный поток RssSampler.

        Returns:
            self для явного последующего stop; повторный start запрещён Thread API."""
        self._thread.start()
        return self

    def stop(self) -> dict:
        """Останавливает sampler и ожидает его поток не более 3 с.

        Returns:
            Полные raw пробы и peak_rss_bytes; отсутствие проб/ошибка/живой поток дают исключение."""
        self._stop.set()
        self._thread.join(timeout=3)
        if self._thread.is_alive():
            raise RuntimeError("Не завершился сборщик RSS")
        if self.errors or not self.samples:
            raise ValueError("Измерение RSS не выполнено полностью: " + repr(self.errors) + "; samples=" + str(len(self.samples)))
        return {"application_pid": self.pid, "interval_s": self.interval,
                "peak_rss_bytes": max(s["rss_bytes"] for s in self.samples),
                "raw": self.samples, "method": "sampled-sum-rss-parent-and-descendants"}


def environment() -> dict:
    """Возвращает фактические ОС, архитектуру, Python и число CPU без данных пользователя."""
    return {"os": platform.platform(), "architecture": platform.machine(),
            "python": platform.python_version(), "logical_cpus": os.cpu_count()}
