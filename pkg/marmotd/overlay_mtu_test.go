package marmotd

import (
	"testing"

	"github.com/takara9/marmot/api"
)

func TestOverlayGuestMTU(t *testing.T) {
	geneve := api.VirtualNetworkSpecOverlayMode(api.Geneve)
	other := api.VirtualNetworkSpecOverlayMode("none")

	runtimeConfigState.mu.Lock()
	orig := runtimeConfigState.cfg
	runtimeConfigState.mu.Unlock()
	t.Cleanup(func() {
		runtimeConfigState.mu.Lock()
		runtimeConfigState.cfg = orig
		runtimeConfigState.mu.Unlock()
	})

	setMTU := func(mtu int) {
		cfg := defaultConfig()
		cfg.OverlayMTU = mtu
		runtimeConfigState.mu.Lock()
		runtimeConfigState.cfg = cfg
		runtimeConfigState.mu.Unlock()
	}

	tests := []struct {
		name string
		mtu  int
		mode *api.VirtualNetworkSpecOverlayMode
		want uint
	}{
		{"geneve with overlay_mtu", 1442, &geneve, 1442},
		{"geneve without overlay_mtu", 0, &geneve, 0},
		{"non-overlay network", 1442, &other, 0},
		{"overlay mode unset", 1442, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setMTU(tt.mtu)
			vnet := api.VirtualNetwork{Spec: api.VirtualNetworkSpec{OverlayMode: tt.mode}}
			if got := overlayGuestMTU(vnet); got != tt.want {
				t.Fatalf("overlayGuestMTU() = %d, want %d", got, tt.want)
			}
		})
	}
}
