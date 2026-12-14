build:
	CGO_ENABLED=0 go build -o dist/hive .

lint:
	@out=$$(gofmt -l $$(git ls-files '*.go' | xargs -r dirname | sort -u)); \
	  if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...
	@if command -v golangci-lint >/dev/null 2>&1; then \
	  golangci-lint run; \
	else \
	  echo "note: golangci-lint absent, the errcheck/nilerr gate did not run"; \
	fi

test:
	go test ./... -count=1 -short -race

clean:
	rm -f dist/hive

.PHONY: build lint test clean
