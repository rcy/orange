export ANTHROPIC_API_KEY=

all:
	go run . legacy run

install:
	go install .

test:
	go test ./...

fmtcheck:
	! gofmt -l $$(git ls-files '*.go') | grep .

fmt:
	gofmt -w $$(git ls-files '*.go')

checks: fmtcheck test
