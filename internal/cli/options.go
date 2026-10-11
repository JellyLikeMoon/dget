package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/JellyLikeMoon/dget/internal/reference"
)

type Options struct {
	Image    string
	Arch     string
	Registry string
	Proxy    string
	Username string
	Password string
	Sync     int
	Help     bool
	Tags     bool
	Print    bool
	Debug    bool
}

type UsageError struct {
	Message string
}

func (e *UsageError) Error() string {
	return e.Message
}

func Parse(args []string) (Options, error) {
	options := Options{
		Arch:     "linux/amd64",
		Registry: "registry-1.docker.io",
		Sync:     3,
	}
	var positionals []string

	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--" {
			positionals = append(positionals, args[index+1:]...)
			break
		}
		if strings.HasPrefix(argument, "--") {
			name, inlineValue, hasInlineValue := splitLongOption(argument)
			if name == "" {
				return Options{}, usageError("option name is empty")
			}
			if isBooleanOption(name) {
				if hasInlineValue {
					return Options{}, usageError("--%s does not accept a value", name)
				}
				setBooleanOption(&options, name)
				continue
			}
			if !isValueOption(name) {
				return Options{}, usageError("unknown option --%s", name)
			}

			value := inlineValue
			if !hasInlineValue {
				if index+1 >= len(args) || strings.HasPrefix(args[index+1], "--") {
					return Options{}, usageError("--%s requires a value", name)
				}
				index++
				value = args[index]
			}
			if value == "" {
				return Options{}, usageError("--%s requires a value", name)
			}
			if err := setValueOption(&options, name, value); err != nil {
				return Options{}, err
			}
			continue
		}
		if strings.HasPrefix(argument, "-") {
			suggestion := "--" + strings.TrimLeft(argument, "-")
			if argument == "-h" {
				suggestion = "--help"
			}
			return Options{}, usageError("single-dash option %q is not supported; use %q", argument, suggestion)
		}
		positionals = append(positionals, argument)
	}

	if len(positionals) > 1 || (len(positionals) == 0 && !options.Help) {
		return Options{}, usageError("exactly one image argument is required")
	}
	if len(positionals) == 1 {
		options.Image = positionals[0]
	}
	if options.Help {
		return options, nil
	}
	if (options.Username == "") != (options.Password == "") {
		return Options{}, usageError("--username and --password must be provided together")
	}
	if options.Tags && options.Print {
		return Options{}, usageError("--tags and --print are mutually exclusive")
	}
	if options.Tags {
		image, err := reference.ParseImage(options.Image, options.Registry)
		if err != nil {
			return Options{}, usageError("--tags requires a valid untagged image: %v", err)
		}
		if image.ExplicitTag || image.ExplicitDigest {
			return Options{}, usageError("--tags requires an untagged image name")
		}
	}

	return options, nil
}

func splitLongOption(argument string) (name, value string, hasValue bool) {
	option := strings.TrimPrefix(argument, "--")
	name, value, hasValue = strings.Cut(option, "=")
	return name, value, hasValue
}

func isBooleanOption(name string) bool {
	switch name {
	case "help", "tags", "print", "debug":
		return true
	default:
		return false
	}
}

func isValueOption(name string) bool {
	switch name {
	case "arch", "registry", "proxy", "username", "password", "sync":
		return true
	default:
		return false
	}
}

func setBooleanOption(options *Options, name string) {
	switch name {
	case "help":
		options.Help = true
	case "tags":
		options.Tags = true
	case "print":
		options.Print = true
	case "debug":
		options.Debug = true
	}
}

func setValueOption(options *Options, name, value string) error {
	switch name {
	case "arch":
		options.Arch = value
	case "registry":
		options.Registry = value
	case "proxy":
		options.Proxy = value
	case "username":
		options.Username = value
	case "password":
		options.Password = value
	case "sync":
		concurrency, err := strconv.Atoi(value)
		if err != nil || concurrency <= 0 {
			return usageError("--sync requires a positive integer, got %q", value)
		}
		options.Sync = concurrency
	}
	return nil
}

func usageError(format string, arguments ...interface{}) *UsageError {
	return &UsageError{Message: fmt.Sprintf(format, arguments...)}
}
