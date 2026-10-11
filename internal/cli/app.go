package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/JellyLikeMoon/dget/internal/progress"
	"github.com/JellyLikeMoon/dget/internal/pull"
	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/JellyLikeMoon/dget/internal/registry"
	"golang.org/x/term"
)

type Dependencies struct {
	Stdout        io.Writer
	Stderr        io.Writer
	WorkDir       string
	IsTerminal    func() bool
	Now           func() time.Time
	NewHTTPClient func(string) (*http.Client, registry.ProxyInfo, error)
}

func Run(ctx context.Context, args []string, dependencies Dependencies) int {
	dependencies = normalizeDependencies(dependencies)
	options, err := Parse(args)
	if err != nil {
		return writeUsageError(dependencies.Stderr, err)
	}
	if options.Help {
		if _, err := io.WriteString(dependencies.Stdout, HelpText()); err != nil {
			fmt.Fprintf(dependencies.Stderr, "dget: write help: %v\n", err)
			return 1
		}
		return 0
	}

	image, err := reference.ParseImage(options.Image, options.Registry)
	if err != nil {
		return writeUsageError(dependencies.Stderr, err)
	}
	platform, err := reference.ParsePlatform(options.Arch)
	if err != nil {
		return writeUsageError(dependencies.Stderr, err)
	}
	httpClient, proxyInfo, err := dependencies.NewHTTPClient(options.Proxy)
	if err != nil {
		return writeUsageError(dependencies.Stderr, err)
	}

	operationStderr := dependencies.Stderr
	if options.Debug {
		operationStderr = &synchronizedWriter{writer: operationStderr}
	}
	logger := newLogger(operationStderr, options.Debug)
	logger.Debug(
		"registry configuration",
		"registry", image.Registry,
		"scope", image.Scope(),
		"proxy_source", proxyInfo.Source,
		"proxy_scheme", proxyInfo.Scheme,
		"proxy_host", proxyInfo.Host,
	)
	registryClient := registry.NewClient(
		httpClient,
		registry.Credentials{Username: options.Username, Password: options.Password},
		logger,
	)

	var observer progress.Observer
	if options.Debug || !dependencies.IsTerminal() {
		observer = progress.NewLine(operationStderr)
	} else {
		observer = progress.NewTerminal(operationStderr, 80, options.Sync)
	}
	archivePath, operationErr := runOperation(
		ctx,
		options,
		dependencies,
		image,
		platform,
		registryClient,
		observer,
		logger,
	)
	closeErr := observer.Close()
	if operationErr != nil && closeErr != nil {
		operationErr = errors.Join(operationErr, closeErr)
	} else if operationErr == nil {
		operationErr = closeErr
	}
	if operationErr == nil && archivePath != "" {
		if _, err := fmt.Fprintln(dependencies.Stdout, archivePath); err != nil {
			operationErr = fmt.Errorf("write archive path: %w", err)
		}
	}
	if operationErr == nil {
		return 0
	}
	if errors.Is(operationErr, context.Canceled) || errors.Is(operationErr, context.DeadlineExceeded) ||
		ctx.Err() != nil {
		fmt.Fprintf(dependencies.Stderr, "dget: interrupted: %v\n", operationErr)
		return 130
	}
	fmt.Fprintf(dependencies.Stderr, "dget: %v\n", operationErr)
	return 1
}

func runOperation(
	ctx context.Context,
	options Options,
	dependencies Dependencies,
	image reference.Image,
	platform reference.Platform,
	registryClient *registry.Client,
	observer progress.Observer,
	logger *slog.Logger,
) (string, error) {
	if options.Tags {
		tags, err := registryClient.ListTags(ctx, image)
		if err != nil {
			return "", err
		}
		for _, tag := range tags {
			if _, err := fmt.Fprintln(dependencies.Stdout, tag); err != nil {
				return "", fmt.Errorf("write tag list: %w", err)
			}
		}
		return "", nil
	}

	resolved, err := registryClient.Resolve(ctx, image, platform)
	if err != nil {
		return "", err
	}
	logger.Debug(
		"manifest resolved",
		"manifest_media_type", resolved.ManifestMediaType,
		"selected_platform", resolved.Platform.String(),
		"manifest_digest", resolved.ManifestDigest.String(),
	)
	if options.Print {
		var formatted bytes.Buffer
		if err := json.Indent(&formatted, resolved.ManifestRaw, "", "  "); err != nil {
			return "", fmt.Errorf("format selected manifest: %w", err)
		}
		formatted.WriteByte('\n')
		if _, err := dependencies.Stdout.Write(formatted.Bytes()); err != nil {
			return "", fmt.Errorf("write selected manifest: %w", err)
		}
		return "", nil
	}

	puller, err := pull.New(registryClient, pull.Options{
		Concurrency: options.Sync,
		CacheDir:    filepath.Join(dependencies.WorkDir, ".dget-cache"),
		OutputDir:   dependencies.WorkDir,
		Observer:    observer,
		Logger:      logger,
	})
	if err != nil {
		return "", err
	}
	result, err := puller.Pull(ctx, resolved)
	if err != nil {
		return "", err
	}
	logger.Debug(
		"archive complete",
		"archive_path", result.Path,
		"archive_size", result.Size,
		"duration", result.Duration,
	)
	return result.Path, nil
}

func writeUsageError(writer io.Writer, err error) int {
	fmt.Fprintf(writer, "dget: %v\nTry 'dget --help' for more information.\n", err)
	return 2
}

func normalizeDependencies(dependencies Dependencies) Dependencies {
	if dependencies.Stdout == nil {
		dependencies.Stdout = io.Discard
	}
	if dependencies.Stderr == nil {
		dependencies.Stderr = io.Discard
	}
	if dependencies.WorkDir == "" {
		dependencies.WorkDir = "."
	}
	if dependencies.IsTerminal == nil {
		dependencies.IsTerminal = func() bool { return false }
	}
	if dependencies.Now == nil {
		dependencies.Now = time.Now
	}
	if dependencies.NewHTTPClient == nil {
		dependencies.NewHTTPClient = registry.NewHTTPClient
	}
	return dependencies
}

func SystemDependencies() Dependencies {
	workDirectory, err := os.Getwd()
	if err != nil {
		workDirectory = "."
	}
	return Dependencies{
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		WorkDir: workDirectory,
		IsTerminal: func() bool {
			return term.IsTerminal(int(os.Stderr.Fd()))
		},
		Now:           time.Now,
		NewHTTPClient: registry.NewHTTPClient,
	}
}
