# LightsOn

- CLI implementation: Go in `cmd/lightson` and `cli`; macOS interfaces may use small CGo wrappers.
- Keep existing module responsibilities and keep disk reads, database work, sampling and diff computation outside UI rendering.
- Runtime limits, intervals and paths live in `config/settings.json`; the macOS deployment target lives in `config/build.env`. Avoid duplicated settings.
- Go tests stay next to the implementation and use temporary files and directories. Never modify real user files during tests.
- Before delivery run `go test ./...`, `go test -race ./...`, `go vet ./...`, and verify terminal interactions and both binary slices when relevant. Cross-compiling Intel does not count as Intel hardware testing.
- Version and build are recorded in `cli/version.json`. Start at 0.1.0; fixes increment patch, new features increment minor, and a stable public release uses 1.0.0. Do not create tags or releases unless requested.
- Commit subjects use concise English `type: summary` or `type(scope): summary`, with a lowercase type and no trailing period.
