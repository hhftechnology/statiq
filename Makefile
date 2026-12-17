.PHONY: check fmt vet test lint smoke vuln cover fuzz clean

check: fmt vet test cover

fmt:
	files=$$(gofmt -l *.go) && test -z "$$files"

vet:
	go vet ./...

test:
	go test -race -count=1 -coverprofile=coverage.out ./...

lint:
	golangci-lint run

smoke:
	bash scripts/traefik-smoke.sh

vuln:
	govulncheck ./...

cover:
	@total=$$(go tool cover -func coverage.out | awk '/^total:/ {gsub(/%/, "", $$3); print $$3}') && \
		printf 'Statement coverage: %s%% (minimum 90%%)\n' "$$total" && \
		awk -v coverage="$$total" 'BEGIN { exit !(coverage + 0 >= 90) }'

fuzz:
	go test -list '^FuzzServeHTTP$$' . | grep -Fxq FuzzServeHTTP
	go test -run '^$$' -fuzz '^FuzzServeHTTP$$' -fuzztime 10s -parallel 2 .

clean:
	rm -f coverage.out
