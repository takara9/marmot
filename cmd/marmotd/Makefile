GO=go
PROGRAM	= marmotd
all:	$(PROGRAM)

TAG := $(shell cat ../../TAG)
BINDIR = ../../dist/marmot-v$(TAG)

include ../../buildinfo.mk

$(PROGRAM): $(%.go)
	cp ../../TAG ../../pkg/marmotd/version.txt
	echo $(BINDIR)
	mkdir -p $(BINDIR)
	go build -ldflags "$(BUILD_LDFLAGS)" -o $(BINDIR)/$@ $^

.PHONY:	clean
clean:
	rm -fr $(BINDIR)

.PHONY:	install
install:
	rm -f /usr/local/bin/$(PROGRAM)
	install -m 0755 $(PROGRAM) /usr/local/bin

.PHONY: test
test:
	$(GO) test -v -race . -ginkgo.v -ginkgo.fail-fast -ginkgo.show-node-events -coverprofile cover.out
	#$(GINKGO) -v --race --focus-file mock-server_test.go

.PHONY:	set-version
set-version:
	sed s/MARMOT_VERSION/${TAG}/ cmd/version._ > cmd/version.go
