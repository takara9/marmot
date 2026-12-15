GO=go

.PHONY: test-alb
test-alb:
	$(GO) test . -run 'LoadBalancer' -v -race -count=1 -coverprofile cover-alb.out
	chown ubuntu:ubuntu cover-alb.out
