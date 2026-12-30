module github.com/Alex-Zechariah-02/fetch

// An older toolchain refuses the module rather than build it with older semantics.
go 1.26.0

toolchain go1.27.5

// The shop has no Go code.
ignore ./client

require (
	github.com/Alex-Zechariah-02/apiward v0.2.1-0.20261230103103-b5752c972e60
	github.com/go-jose/go-jose/v4 v4.1.9
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	go.yaml.in/yaml/v4 v4.0.0
	golang.org/x/crypto v0.62.0
	golang.org/x/sys v0.51.0
	golang.org/x/term v0.49.0
	modernc.org/sqlite v1.64.0
	pgregory.net/rapid v1.3.0
)

require (
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.2.2 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/text v0.45.0 // indirect
	modernc.org/libc v1.83.3 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.13.2 // indirect
)
