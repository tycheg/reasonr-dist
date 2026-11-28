module github.com/tycheg/reasonr-dist

go 1.27.4

require (
	github.com/jackc/pgx/v5 v5.13.0
	github.com/mxschmitt/playwright-go v0.6401.0
	github.com/twmb/franz-go v1.22.3
	github.com/twmb/franz-go/pkg/kmsg v1.15.2
	github.com/tycheg/reasonr-compiler v0.2.0
	github.com/tycheg/reasonr-engine v0.2.0
	github.com/tycheg/reasonr-engine/port v0.2.0
	github.com/tycheg/reasonr-kafka v0.2.0
	github.com/tycheg/reasonr-mongodb v0.2.0
	github.com/tycheg/reasonr-postgres v0.2.0
	github.com/tycheg/reasonr-stateless v0.2.0
	github.com/tycheg/reasonr-vault v0.2.0
	github.com/tycheg/reasonr-web/bundle v0.2.0
	github.com/tycheg/reasonr-web/driver v0.2.0
	go.mongodb.org/mongo-driver/v2 v2.10.1
)

require (
	github.com/deckarep/golang-set/v2 v2.9.0 // indirect
	github.com/go-stack/stack v1.8.1 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.4 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	github.com/xdg-go/scram v1.4.0 // indirect
	github.com/xdg-go/stringprep v1.0.5 // indirect
	github.com/youmark/pkcs8 v0.0.0-20240726163527-a2c0da244d78 // indirect
	go.mongodb.org/mongo-driver v1.17.10 // indirect
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

// lz4 v4.1.32 and later do not assemble on amd64 in a binary plugin ("when
// dynamic linking, R15 is clobbered"): a plugin links the packages of the
// host with -buildmode=plugin, so reasonrd stays on the last version that does
// (make smoke checks it).
replace github.com/pierrec/lz4/v4 => github.com/pierrec/lz4/v4 v4.1.31
