GO=go

.PHONY: test-alb
test-alb:
	$(GO) test . -run 'LoadBalancer|TestController' -ginkgo.focus='[Aa]pplicationLoadBalancer' -v -race -count=1 -ginkgo.v -coverprofile cover-alb.out
	chown ubuntu:ubuntu cover-alb.out
