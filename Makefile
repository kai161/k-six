BIN ?= $(HOME)/.local/bin/agent-trace
LDFLAGS := -s -w

.PHONY: test build install uninstall doctor clean

test:
	go vet ./...
	go test ./...

build:
	go build -ldflags="$(LDFLAGS)" -o ./agent-trace .

install: build
	mkdir -p $(dir $(BIN))
	install -m 755 ./agent-trace $(BIN)
	rm -f ./agent-trace
	$(BIN) install

install-with-codex: build
	mkdir -p $(dir $(BIN))
	install -m 755 ./agent-trace $(BIN)
	rm -f ./agent-trace
	$(BIN) install --codex-approval

uninstall:
	$(BIN) uninstall || true
	rm -f $(BIN)

doctor:
	$(BIN) doctor

clean:
	rm -f ./agent-trace
