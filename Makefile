STATICCHECK = honnef.co/go/tools/cmd/staticcheck@v0.8.2

.PHONY: build test test-podman lint

build:
	go build -o otary .

test:
	go test ./...

# Builds small images with the real Podman. It downloads nothing.
test-podman:
	OTARY_TEST_PODMAN=1 go test -count=1 -run TestRealPodman -v .

lint:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go run $(STATICCHECK) ./...
