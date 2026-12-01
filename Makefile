PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin
BIN    := $(DESTDIR)$(BINDIR)/docket

.PHONY: install
# Never cp over the running binary: macOS kills an overwritten executable
# (exit 137) and the tick loop fails meanwhile. Build aside, rm, then copy.
install:
	@tmp=$$(mktemp) && trap 'rm -f "$$tmp"' EXIT && \
	go build -o "$$tmp" ./cmd/docket && \
	mkdir -p "$(DESTDIR)$(BINDIR)" && \
	rm -f "$(BIN)" && cp "$$tmp" "$(BIN)" && chmod 755 "$(BIN)" && \
	if [ "$$(uname)" = Darwin ]; then codesign --force --sign - "$(BIN)"; fi && \
	echo "installed $(BIN)"
