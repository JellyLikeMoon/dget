package cli

const helpText = `NAME
    dget - download an OCI image as an importable Docker archive

SYNOPSIS
    dget [OPTIONS] IMAGE
    dget --help

DESCRIPTION
    dget pulls an image from an OCI Distribution registry and writes a gzip
    Docker archive in the current directory. The archive is intended for
    docker load, podman load, or nerdctl load.

    Options use double hyphens only. Both --name VALUE and --name=VALUE are
    accepted for options that take a value.

ARGUMENTS
    IMAGE
        Image name in NAME[:TAG] or NAME@DIGEST form. A registry host and
        optional port may prefix the name.

        Examples: alpine, ghcr.io/acme/app:v1,
        registry.example:5000/team/app@sha256:<64 hexadecimal characters>.

OPTIONS
    --help
        Print this help text and exit. This option carries no value.
        Example: dget --help

    --arch OS/ARCH[/VARIANT]
        Select the target OCI platform. ARM64 variant 8 may be written as v8
        or 8; linux/arm64 prefers V8 when the manifest supplies variants.
        default: linux/amd64. Example: --arch linux/arm64/v8

    --registry HOST[:PORT]
        Set the default registry for IMAGE values without an explicit registry.
        Do not include a URL scheme or repository path. An explicit registry
        in IMAGE takes precedence over this option.
        default: registry-1.docker.io. Example: --registry harbor.example:5000

    --proxy URL
        Use an explicit proxy. Accepted forms are http://HOST:PORT,
        https://HOST:PORT, socks5://HOST:PORT, socks5h://HOST:PORT, and
        HOST:PORT. URL user information is accepted but never printed.
        This option takes precedence over proxy environment variables.
        Example: --proxy socks5h://127.0.0.1:1080

    --username USER
        Registry user name. It must be supplied together with --password.
        Example: --username octocat

    --password VALUE
        Registry password or access token. It must be supplied together with
        --username and is redacted from diagnostics.
        Example: --password TOKEN

    --sync N
        Set the maximum number of simultaneous blob downloads. N must be a
        positive integer. default: 3. Example: --sync 6

    --tags
        List every tag for an untagged IMAGE instead of downloading it.
        This option carries no value and is mutually exclusive with --print.
        Example: dget --tags ghcr.io/acme/app

    --print
        Print the resolved image manifest instead of downloading it.
        This option carries no value and is mutually exclusive with --tags.
        Example: dget --print --arch linux/arm64/v8 alpine

    --debug
        Emit line-oriented diagnostic events for requests, authentication,
        retries, cache decisions, progress, timings, and final errors.
        Credentials and sensitive URL values are always redacted.
        Example: dget --debug alpine

ENVIRONMENT
    HTTP_PROXY, HTTPS_PROXY
        Proxy URLs used when --proxy is not supplied.

    NO_PROXY
        Comma-separated hosts that bypass environment proxies.

EXIT STATUS
    0   Operation completed successfully.
    1   Network, authentication, registry, integrity, file, or archive error.
    2   Invalid option, image reference, or platform.
    130 Operation interrupted by the user.

EXAMPLES
    dget alpine
    dget --arch linux/arm64/v8 --sync 6 ghcr.io/acme/app:v1
    dget --proxy http://127.0.0.1:8080 --username USER --password TOKEN alpine
    dget --tags registry.example:5000/team/app
`

func HelpText() string {
	return helpText
}
