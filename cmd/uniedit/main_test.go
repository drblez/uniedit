package main

import "testing"

func TestCLIInformationalModesReturnWithoutGUI(t *testing.T) {
	for _, arguments := range [][]string{{"--help"}, {"--version"}} {
		if code := run(arguments); code != 0 {
			t.Fatal(arguments, code)
		}
	}
}
func TestCLIInvalidArgumentsReturnTwoBeforeGUI(t *testing.T) {
	for _, arguments := range [][]string{{"--unknown"}, {"--help", "file"}, {"--version", "--read-only"}, {"file\x00name"}} {
		if code := run(arguments); code != 2 {
			t.Fatal(arguments, code)
		}
	}
}
