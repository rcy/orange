export ANTHROPIC_API_KEY=

all:
	go run . run

install:
	go install .

test:
	go test ./...
