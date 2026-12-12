# Contributing

Contributions are welcome: bug reports, fixes, and new features.

## Reporting bugs and asking for features

Open an issue at <https://github.com/JamesWoolfenden/ghat/issues>. Include the
command you ran, the ghat version (`ghat version`), what you expected and what
happened. Security problems go through [SECURITY.md](SECURITY.md), not a public issue.

## Making a change

1. Fork the repository and branch from `master`.
2. Install [pre-commit](https://pre-commit.com/) and run `pre-commit install`.
   The hooks run `go fmt`, `golangci-lint`, `go mod tidy`, the unit tests and
   markdown/shell linting on every commit. A change should pass them.
3. Build and test locally:

   ```shell
   go build ./...
   go vet ./...
   go test ./...
   ```

4. Open a pull request against `master` and describe what changed and why.
   CI runs the tests on Linux, macOS and Windows, plus zizmor, CodeQL and Scorecard.

## Coding standards

- Format with `gofmt` and satisfy `golangci-lint` (configured in the repo).
- Keep changes focused. One concern per pull request.
- Document user-visible behaviour in `README.md`.

## Tests

New features and bug fixes must come with tests. A bug fix should include a test
that fails without the fix. Tests live next to the code in `src/core/`, and network
access is faked in tests (for example the in-memory registry and OSV fakes), so
`go test ./...` does not need the internet.

## Releases

Maintainers tag releases on `master` as `v0.1.N`; the release workflow builds the
binaries and publishes them.
