#define _GNU_SOURCE
#include <errno.h>
#include <linux/audit.h>
#include <linux/filter.h>
#include <linux/seccomp.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <signal.h>
#include <sys/ptrace.h>
#include <sys/prctl.h>
#include <sys/socket.h>
#include <sys/syscall.h>
#include <sys/types.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>

#if defined(__x86_64__)
#define TEST_AUDIT_ARCH AUDIT_ARCH_X86_64
#elif defined(__aarch64__)
#define TEST_AUDIT_ARCH AUDIT_ARCH_AARCH64
#else
#error Unsupported Linux host for the offline test harness
#endif

/** Устанавливает фильтр только текущему процессу/его потомкам.
 * AF_UNIX остаётся для Qt/IPC; создание остальных сетевых сокетов даёт EPERM.
 * Возвращает 0 при подтверждённом seccomp, -1 при ошибке без запуска приложения. */
static int install_offline(void) {
  struct sock_filter code[] = {
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, arch)),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, TEST_AUDIT_ARCH, 1, 0),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_KILL_PROCESS),
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, nr)),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, __NR_socket, 0, 3),
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, args[0])),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, AF_UNIX, 1, 0),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_ERRNO | EPERM),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_ALLOW),
  };
  struct sock_fprog program = {(unsigned short)(sizeof(code) / sizeof(code[0])), code};
  if (prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0)
    return -1;
  return prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, &program);
}

/** Проверяет реальный запрет IPv4/IPv6 и сохранение Unix IPC, без connect. */
static int probe(void) {
  if (install_offline() != 0)
    return 111;
  const int families[] = {AF_INET, AF_INET6};
  for (unsigned i = 0; i < sizeof(families) / sizeof(families[0]); ++i) {
    errno = 0;
    int fd = socket(families[i], SOCK_STREAM | SOCK_CLOEXEC, 0);
    if (fd >= 0) { close(fd); return 112; }
    if (errno != EPERM)
      return 113;
  }
  int fd = socket(AF_UNIX, SOCK_STREAM | SOCK_CLOEXEC, 0);
  if (fd < 0)
    return 114;
  close(fd);
  puts("{\"offline\":true,\"unix_ipc\":true}");
  return 0;
}

/** ABI PTRACE_GET_SYSCALL_INFO: entry/exit различаются kernel op, не эвристикой.
 * Это работает и при clone/exec/signal stops, где чередование entry/exit неверно. */
struct call_info {
  uint8_t op, padding[3];
  uint32_t arch;
  uint64_t instruction, stack;
  union {
    struct { uint64_t number, args[6]; } entry;
    struct { int64_t result; uint8_t is_error; } exit;
  } value;
};

/** Один собственный traced TID; harness лимит не относится к числу документов. */
struct trace_slot {
  pid_t pid;
  long number;
  int selected;
};
/** Bounded таблица служит только тесту; превышение завершает harness с FAIL. */
static struct trace_slot slots[4096];

/** Возвращает bounded слот TID, создавая его при первом stop. */
static struct trace_slot *slot_for(pid_t pid) {
  struct trace_slot *empty = NULL;
  for (size_t i = 0; i < sizeof(slots) / sizeof(slots[0]); ++i) {
    if (slots[i].pid == pid)
      return &slots[i];
    if (!slots[i].pid && !empty)
      empty = &slots[i];
  }
  if (empty)
    empty->pid = pid;
  return empty;
}

/** Печатает JSON string, не считывая содержимое открываемых файлов. */
static void json_string(FILE *out, const char *text) {
  fputc('"', out);
  for (const unsigned char *p = (const unsigned char *)text; *p; ++p) {
    if (*p == '\\' || *p == '"') { fputc('\\', out); fputc(*p, out); }
    else if (*p < 32 || *p >= 127) fprintf(out, "\\u%04x", *p);
    else fputc(*p, out);
  }
  fputc('"', out);
}

/** Читает только путь аргумента собственного tracee, максимум один bounded frame. */
static void read_path(pid_t pid, uint64_t address, char *out, size_t capacity) {
  size_t used = 0;
  while (used + sizeof(long) < capacity) {
    errno = 0;
    long value = ptrace(PTRACE_PEEKDATA, pid, (void *)(uintptr_t)(address + used), 0);
    if (value == -1 && errno) break;
    unsigned char bytes[sizeof(long)];
    memcpy(bytes, &value, sizeof(value));
    for (size_t i = 0; i < sizeof(value) && used + 1 < capacity; ++i) {
      out[used++] = (char)bytes[i];
      if (!bytes[i]) return;
    }
  }
  out[used] = 0;
}

/** Выбирает лишь file/network/exec metadata, не read/write/IPC payload. */
static const char *selected_call(long number, int *path_arg) {
  *path_arg = -1;
  if (number == __NR_socket) return "socket";
  if (number == __NR_connect) return "connect";
  if (number == __NR_bind) return "bind";
  if (number == __NR_execve) { *path_arg = 0; return "execve"; }
  if (number == __NR_openat) { *path_arg = 1; return "openat"; }
#ifdef __NR_open
  if (number == __NR_open) { *path_arg = 0; return "open"; }
#endif
#ifdef __NR_openat2
  if (number == __NR_openat2) { *path_arg = 1; return "openat2"; }
#endif
#ifdef __NR_execveat
  if (number == __NR_execveat) { *path_arg = 1; return "execveat"; }
#endif
  return NULL;
}

/** Просит kernel о ptrace stop только для metadata syscalls. Остальные вызовы
 * не останавливаются: измерение памяти сохраняет production deadline 250 мс. */
static int install_observer(void) {
  struct sock_filter code[40];
  unsigned used = 0;
  code[used++] = (struct sock_filter)BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, nr));
  for (long nr = 0; nr < 1024; ++nr) {
    int path_arg;
    if (!selected_call(nr, &path_arg)) continue;
    code[used++] = (struct sock_filter)BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, nr, 0, 1);
    code[used++] = (struct sock_filter)BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_TRACE);
  }
  code[used++] = (struct sock_filter)BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_ALLOW);
  struct sock_fprog program = {(unsigned short)used, code};
  return prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, &program);
}

/** Наблюдает только fork/clone потомков запущенного child до физического выхода.
 * log содержит syscall/path/family/result и родство PID, без document/query bytes.
 * Возвращает exit code root child; любая ошибка ptrace считается FAIL harness. */
static int trace_children(pid_t root, FILE *log) {
  int root_code = 115;
  const long options = PTRACE_O_TRACESECCOMP | PTRACE_O_TRACEFORK |
                       PTRACE_O_TRACEVFORK | PTRACE_O_TRACECLONE |
                       PTRACE_O_TRACEEXEC | PTRACE_O_EXITKILL;
  for (;;) {
    int status;
    pid_t pid = waitpid(-1, &status, __WALL);
    if (pid < 0) { if (errno == EINTR) continue; if (errno == ECHILD) break; return 116; }
    struct trace_slot *slot = slot_for(pid);
    if (!slot) return 117;
    if (WIFEXITED(status) || WIFSIGNALED(status)) {
      if (pid == root)
        root_code = WIFEXITED(status) ? WEXITSTATUS(status) : 128 + WTERMSIG(status);
      fprintf(log, "{\"kind\":\"exit\",\"pid\":%ld,\"status\":%d}\n", (long)pid, status);
      memset(slot, 0, sizeof(*slot));
      continue;
    }
    if (!WIFSTOPPED(status)) continue;
    const unsigned event = (unsigned)status >> 16;
    int signal = WSTOPSIG(status);
    if (event == PTRACE_EVENT_FORK || event == PTRACE_EVENT_VFORK || event == PTRACE_EVENT_CLONE) {
      unsigned long child = 0;
      if (ptrace(PTRACE_GETEVENTMSG, pid, 0, &child) != 0) return 118;
      fprintf(log, "{\"kind\":\"clone\",\"parent\":%ld,\"child\":%lu}\n", (long)pid, child);
      signal = 0;
    } else if (event == PTRACE_EVENT_SECCOMP) {
      struct call_info info;
      memset(&info, 0, sizeof(info));
      if (ptrace(PTRACE_GET_SYSCALL_INFO, pid, sizeof(info), &info) < 0) {
        // SIGKILL другого потока может завершить TID между wait stop и ptrace.
        // Полезная работа после этого stop уже невозможна; ждём exit event.
        if (errno == ESRCH) continue;
        fprintf(log,"{\"kind\":\"trace-error\",\"pid\":%ld,\"errno\":%d}\n",(long)pid,errno);
        return 119;
      }
      if (info.op == 3) {
        int path_arg;
        const char *name = selected_call((long)info.value.entry.number, &path_arg);
        slot->selected = name != NULL; slot->number = (long)info.value.entry.number;
        if (name) {
          fprintf(log, "{\"kind\":\"syscall\",\"phase\":\"entry\",\"pid\":%ld,\"call\":", (long)pid);
          json_string(log, name);
          if (path_arg >= 0) { char path[1024]; read_path(pid, info.value.entry.args[path_arg], path, sizeof(path)); fputs(",\"path\":", log); json_string(log, path); }
          if (slot->number == __NR_socket) fprintf(log, ",\"family\":%llu", (unsigned long long)info.value.entry.args[0]);
          fputs("}\n", log);
        }
      } else if (info.op == 2 && slot->selected) {
        fprintf(log, "{\"kind\":\"syscall\",\"phase\":\"exit\",\"pid\":%ld,\"number\":%ld,\"result\":%lld}\n", (long)pid, slot->number, (long long)info.value.exit.result);
      }
      signal = 0;
    } else if (signal == SIGSTOP || signal == SIGTRAP) {
      if (ptrace(PTRACE_SETOPTIONS, pid, 0, options) != 0 && errno != ESRCH) return 120;
      signal = 0;
    }
    if (ptrace(PTRACE_CONT, pid, 0, signal) != 0 && errno != ESRCH) return 121;
  }
  return root_code;
}

/** Запускает только переданный executable, shell expansion отсутствует.
 * @param argc Число CLI аргументов; @param argv --probe либо --trace log -- exe args.
 * @return Exit code child/проверки, ненулевой код при неподтверждённой изоляции. */
int main(int argc, char **argv) {
  if (argc == 2 && strcmp(argv[1], "--probe") == 0)
    return probe();
  if (argc < 5 || strcmp(argv[1], "--trace") != 0 || strcmp(argv[3], "--") != 0)
    return 122;
  umask(0077);
  FILE *log = fopen(argv[2], "wx");
  if (!log) return 123;
  pid_t child = fork();
  if (child < 0) { fclose(log); return 124; }
  if (child == 0) {
    fclose(log);
    if (ptrace(PTRACE_TRACEME, 0, 0, 0) != 0) _exit(125);
    raise(SIGSTOP);
    if (install_offline() != 0 || install_observer() != 0) _exit(126);
    execvp(argv[4], &argv[4]);
    _exit(127);
  }
  int code = trace_children(child, log);
  if (code >= 115 && code <= 124) kill(child, SIGKILL);
  if (fclose(log) != 0) return 128;
  return code;
}
