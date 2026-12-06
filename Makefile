LAMBDA_TARGETS := webhook provisioner reaper
DIST_DIR := dist

.PHONY: test vet build package clean $(LAMBDA_TARGETS)

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

build: export GOOS=linux
build: export GOARCH=arm64
build: export CGO_ENABLED=0
build: $(LAMBDA_TARGETS)

$(LAMBDA_TARGETS):
	go build -tags lambda.norpc -trimpath -ldflags="-s -w" -o $(DIST_DIR)/$@/bootstrap ./cmd/$@

package: build
	go run ./tools/ziplambda $(LAMBDA_TARGETS)

clean:
ifeq ($(OS),Windows_NT)
	if exist $(DIST_DIR) rmdir /s /q $(DIST_DIR)
else
	rm -rf $(DIST_DIR)
endif
