export ANTHROPIC_API_KEY=

all:
	go run . run

test:
	go test ./...

install:
	go install .

test:
	go test ./...
