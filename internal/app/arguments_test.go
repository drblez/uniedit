package app

import (
	"errors"
	"reflect"
	"testing"
)

func TestStartupArgumentsPreserveLiteralFilenamesAndReadOnly(t *testing.T) {
	for _, input := range []struct {
		arguments []string
		want      StartupOptions
	}{
		{nil, StartupOptions{}},
		{[]string{"--browse", "file"}, StartupOptions{Browse: true, Paths: []string{"file"}}},
		{[]string{"--help"}, StartupOptions{Mode: StartupHelp}},
		{[]string{"--version"}, StartupOptions{Mode: StartupVersion}},
		{[]string{"--check-runtime"}, StartupOptions{Mode: StartupCheckRuntime}},
		{[]string{"один.txt", "--read-only", "два файла.txt"}, StartupOptions{ReadOnly: true, Paths: []string{"один.txt", "два файла.txt"}}},
		{[]string{"--read-only", "--", "--help", "-", "$(echo test)"}, StartupOptions{ReadOnly: true, Paths: []string{"--help", "-", "$(echo test)"}}},
		{[]string{"--wait", "--", "-сообщение коммита"}, StartupOptions{Wait: true, Paths: []string{"-сообщение коммита"}}},
		{[]string{"-multiInst", "file"}, StartupOptions{Wait: true, Paths: []string{"file"}}},
		{[]string{"-nosession"}, StartupOptions{Wait: true}},
		{[]string{"-multiInst", "-nosession", "--read-only", "file"}, StartupOptions{Wait: true, ReadOnly: true, Paths: []string{"file"}}},
		{[]string{"--", "--wait", "-multiInst", "-nosession"}, StartupOptions{Paths: []string{"--wait", "-multiInst", "-nosession"}}},
		{[]string{"--", "--read-only"}, StartupOptions{Paths: []string{"--read-only"}}},
		{[]string{"--memory=8192", "file"}, StartupOptions{MemoryLimitBytes: 8192 << 20, Paths: []string{"file"}}},
		{[]string{"--", "--memory=1"}, StartupOptions{Paths: []string{"--memory=1"}}},
	} {
		got, err := ParseArguments(input.arguments)
		if err != nil || !reflect.DeepEqual(got, input.want) {
			t.Fatal(input.arguments, got, err)
		}
	}
}
func TestStartupArgumentSyntaxErrors(t *testing.T) {
	for _, args := range [][]string{{"--unknown"}, {"--help", "file"}, {"--version", "--read-only"}, {"-r"}, {""}, {"a\x00b"}, {string([]byte{0xff})}, {"--memory="}, {"--memory=0"}, {"--memory=-1"}, {"--memory=4ГиБ"}, {"--memory=17592186044416"}} {
		if _, err := ParseArguments(args); !errors.Is(err, ErrArguments) {
			t.Fatal(args, err)
		}
	}
	if ExitOK != 0 || ExitGUI != 1 || ExitArguments != 2 {
		t.Fatal("коды завершения изменены")
	}
}
