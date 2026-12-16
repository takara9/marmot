GO=go

.PHONY: test-alb
test-alb:
	$(GO) test . -run 'LoadBalancer|TestController' -ginkgo.focus='[Aa]pplicationLoadBalancer' -v -race -count=1 -ginkgo.v -coverprofile cover-alb.out
	chown ubuntu:ubuntu cover-alb.out

.PHONY: test-nlb
test-nlb:
	$(GO) test . -run 'NetworkLoadBalancer|TestController' -ginkgo.focus='NetworkLoadBalancer' -v -race -count=1 -ginkgo.v -coverprofile cover-nlb.out
	chown ubuntu:ubuntu cover-nlb.out

.PHONY: test-vpn
test-vpn:
	$(GO) test . -run 'VpnGateway|TestController' -ginkgo.focus='VpnGateway' -v -race -count=1 -ginkgo.v -coverprofile cover-vpn.out
	chown ubuntu:ubuntu cover-vpn.out

.PHONY: test-gateway
test-gateway:
	$(GO) test . -run 'Gateway|TestController' -ginkgo.focus='InternetGateway コントローラー' -v -race -count=1 -ginkgo.v -coverprofile cover-gateway.out
	chown ubuntu:ubuntu cover-gateway.out
