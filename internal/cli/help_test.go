package cli

import (
	"strings"
	"testing"
)

func TestHelpTextContract(t *testing.T) {
	text := HelpText()
	sections := []string{
		"NAME\n",
		"SYNOPSIS\n",
		"DESCRIPTION\n",
		"ARGUMENTS\n",
		"OPTIONS\n",
		"ENVIRONMENT\n",
		"EXIT STATUS\n",
		"EXAMPLES\n",
	}
	last := -1
	for _, section := range sections {
		at := strings.Index(text, section)
		if at <= last {
			t.Fatalf("section %q is missing or out of order", section)
		}
		last = at
	}
	for _, option := range []string{
		"--help",
		"--arch",
		"--registry",
		"--proxy",
		"--username",
		"--password",
		"--sync",
		"--tags",
		"--print",
		"--debug",
	} {
		if !strings.Contains(text, option) {
			t.Errorf("missing %s", option)
		}
	}
	for _, forbidden := range []string{" -h,", " -arch", " -proxy"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("single-dash form leaked: %q", forbidden)
		}
	}
}

func TestHelpTextExplainsEveryOptionValue(t *testing.T) {
	text := HelpText()
	for _, detail := range []string{
		"--arch OS/ARCH[/VARIANT]",
		"default: linux/amd64",
		"--registry HOST[:PORT]",
		"default: registry-1.docker.io",
		"--proxy URL",
		"http://",
		"https://",
		"socks5://",
		"socks5h://",
		"--username USER",
		"--password VALUE",
		"password or access token",
		"--sync N",
		"positive integer",
		"default: 3",
		"mutually exclusive",
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"NO_PROXY",
		"130",
	} {
		if !strings.Contains(text, detail) {
			t.Errorf("missing help detail %q", detail)
		}
	}
}
