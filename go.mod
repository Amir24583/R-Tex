module github.com/Amir24583/artex-claude-plan

go 1.26.10

require github.com/Autumn-27/norma v0.4.11

require (
	github.com/creack/pty v1.1.24 // indirect
	github.com/hinshun/vt10x v0.0.0-20220301184237-5011da428d02 // indirect
	golang.org/x/net v0.55.0 // indirect
)

// Same fork ARTEX builds against.
replace github.com/Autumn-27/norma => github.com/BaaRai/Norma v0.4.11
