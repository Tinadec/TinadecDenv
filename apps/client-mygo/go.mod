module tinadec.dev/denv/client-mygo

go 1.27.3

require (
	github.com/Tinadec/TinadecUI/mygo v0.0.0-20261219174327-9346e68ea690
	github.com/egoist/mygo v1.0.0-beta.11.0.20261211072930-c4e4f37e9c2d
	tinadec.dev/denv/go-sdk v0.0.0
)

require (
	github.com/coder/websocket v1.8.15 // indirect
	github.com/ebitengine/purego v0.11.1 // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	golang.org/x/image v0.46.0 // indirect
	golang.org/x/net v0.59.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/text v0.43.0 // indirect
)

replace tinadec.dev/denv/go-sdk => ../../packages/denv-go
