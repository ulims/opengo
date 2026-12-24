module github.com/ulims/opengo/integrations/http3

go 1.26.0

require (
	github.com/quic-go/quic-go v0.60.0
	github.com/ulims/opengo v0.2.0
)

require (
	github.com/quic-go/qpack v0.6.0 // indirect
	golang.org/x/crypto v0.51.0 // indirect
	golang.org/x/net v0.55.0 // indirect
	golang.org/x/sys v0.45.0 // indirect
	golang.org/x/text v0.37.0 // indirect
)

replace github.com/ulims/opengo => ../..
