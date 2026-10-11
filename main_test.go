package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootMainHelpAndSingleDashRejection(t *testing.T) {
	goBinary := findGoBinary(t)

	help := exec.Command(goBinary, "run", ".", "--help")
	helpOutput, err := help.CombinedOutput()
	if err != nil {
		t.Fatalf("go run --help: %v\n%s", err, helpOutput)
	}
	if !strings.Contains(string(helpOutput), "SYNOPSIS") {
		t.Fatalf("help output = %s", helpOutput)
	}

	singleDash := exec.Command(goBinary, "run", ".", "-h")
	singleDashOutput, err := singleDash.CombinedOutput()
	if err == nil {
		t.Fatal("go run -h succeeded")
	}
	text := string(singleDashOutput)
	if !strings.Contains(text, `use "--help"`) || !strings.Contains(text, "exit status 2") {
		t.Fatalf("single-dash output = %s", text)
	}
}

func findGoBinary(t *testing.T) string {
	t.Helper()
	if goBinary, err := exec.LookPath("go"); err == nil {
		return goBinary
	}
	for _, candidate := range []string{
		filepath.Join(".tools", "go", "bin", "go.exe"),
		filepath.Join(".tools", "go", "bin", "go"),
	} {
		absolute, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if info, statErr := os.Stat(absolute); statErr == nil && !info.IsDir() {
			return absolute
		}
	}
	t.Fatal("go executable is unavailable")
	return ""
}
