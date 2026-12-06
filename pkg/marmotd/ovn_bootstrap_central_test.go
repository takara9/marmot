package marmotd

import (
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

type fakeOvnCentralStore struct {
	central    *db.OvnCentral
	statuses   []api.HostStatus
	registered *db.OvnCentral
	// 登録時に、他ノードが先に登録していた状況を再現する
	winner *db.OvnCentral
}

func (f *fakeOvnCentralStore) GetOvnCentral() (*db.OvnCentral, error) {
	if f.central == nil {
		return nil, db.ErrNotFound
	}
	return f.central, nil
}

func (f *fakeOvnCentralStore) RegisterOvnCentralIfAbsent(c db.OvnCentral) (*db.OvnCentral, bool, error) {
	if f.winner != nil {
		f.central = f.winner
		return f.winner, false, nil
	}
	f.central = &c
	f.registered = &c
	return &c, true, nil
}

func (f *fakeOvnCentralStore) GetAllHostStatus() ([]api.HostStatus, error) { return f.statuses, nil }

func ovnTestHost(name, hostID, ip string, updatedSecondsAgo int) api.HostStatus {
	t := time.Now().Add(-time.Duration(updatedSecondsAgo) * time.Second)
	return api.HostStatus{
		NodeName:    util.StringPtr(name),
		HostId:      util.StringPtr(hostID),
		IpAddress:   util.StringPtr(ip),
		LastUpdated: &t,
	}
}

func setOvnListenerActive(t *testing.T, active bool) {
	t.Helper()
	orig := ovnCentralListenerActive
	ovnCentralListenerActive = func() bool { return active }
	t.Cleanup(func() { ovnCentralListenerActive = orig })
}

func TestResolveOVNRemote_RegisteredCentralIgnoresLeaderAndHostID(t *testing.T) {
	setOvnListenerActive(t, false)
	SetSchedulerLeaderResolver(func() string { return "hv2" })
	t.Cleanup(func() { SetSchedulerLeaderResolver(nil) })
	store := &fakeOvnCentralStore{
		central: &db.OvnCentral{NodeName: "hv1", IpAddress: "10.0.0.1"},
		statuses: []api.HostStatus{
			ovnTestHost("hv1", "00000030", "10.0.0.11", 1),
			ovnTestHost("hv2", "00000001", "10.0.0.2", 1),
		},
	}

	for _, self := range []string{"hv1", "hv2"} {
		got, ok := resolveOVNRemoteFromStore(store, self, "10.0.0.99")
		if !ok || got != "tcp:10.0.0.11:6642" {
			t.Fatalf("self=%s: got (%q, %v), want tcp:10.0.0.11:6642", self, got, ok)
		}
	}
	if store.registered != nil {
		t.Fatalf("registered central must not be overwritten: %+v", store.registered)
	}
}

func TestResolveOVNRemote_FallsBackToStoredIPWithoutHostStatus(t *testing.T) {
	store := &fakeOvnCentralStore{central: &db.OvnCentral{NodeName: "hv1", IpAddress: "10.0.0.1"}}
	got, ok := resolveOVNRemoteFromStore(store, "hv2", "10.0.0.2")
	if !ok || got != "tcp:10.0.0.1:6642" {
		t.Fatalf("got (%q, %v), want tcp:10.0.0.1:6642", got, ok)
	}
}

func TestResolveOVNRemote_ClaimsWhenCurrentlyServingCentral(t *testing.T) {
	setOvnListenerActive(t, true)
	store := &fakeOvnCentralStore{statuses: []api.HostStatus{
		ovnTestHost("hv1", "00000001", "10.0.0.1", 1),
		ovnTestHost("hv2", "00000002", "10.0.0.2", 1),
	}}
	got, ok := resolveOVNRemoteFromStore(store, "hv2", "10.0.0.2")
	if !ok || got != "tcp:10.0.0.2:6642" {
		t.Fatalf("got (%q, %v), want tcp:10.0.0.2:6642", got, ok)
	}
	if store.registered == nil || store.registered.NodeName != "hv2" {
		t.Fatalf("registered = %+v, want hv2", store.registered)
	}
}

func TestResolveOVNRemote_DoesNotClaimWhenOtherActiveHostExists(t *testing.T) {
	setOvnListenerActive(t, false)
	store := &fakeOvnCentralStore{statuses: []api.HostStatus{
		ovnTestHost("hv1", "00000001", "10.0.0.1", 1),
		ovnTestHost("hv2", "00000002", "10.0.0.2", 1),
	}}
	if got, ok := resolveOVNRemoteFromStore(store, "hv2", "10.0.0.2"); ok {
		t.Fatalf("got %q, want keep existing ovn-remote", got)
	}
	if store.registered != nil {
		t.Fatalf("must not register: %+v", store.registered)
	}
}

func TestResolveOVNRemote_ClaimsWhenAloneOrOthersAreStale(t *testing.T) {
	setOvnListenerActive(t, false)
	store := &fakeOvnCentralStore{statuses: []api.HostStatus{
		ovnTestHost("hv1", "00000001", "10.0.0.1", 120),
		ovnTestHost("hv2", "00000002", "10.0.0.2", 1),
	}}
	got, ok := resolveOVNRemoteFromStore(store, "hv2", "10.0.0.2")
	if !ok || got != "tcp:10.0.0.2:6642" {
		t.Fatalf("got (%q, %v), want tcp:10.0.0.2:6642", got, ok)
	}
}

func TestResolveOVNRemote_UsesWinnerWhenAnotherNodeRegisteredFirst(t *testing.T) {
	setOvnListenerActive(t, true)
	store := &fakeOvnCentralStore{
		winner: &db.OvnCentral{NodeName: "hv1", IpAddress: "10.0.0.1"},
	}
	got, ok := resolveOVNRemoteFromStore(store, "hv2", "10.0.0.2")
	if !ok || got != "tcp:10.0.0.1:6642" {
		t.Fatalf("got (%q, %v), want tcp:10.0.0.1:6642", got, ok)
	}
}

func TestResolveOVNRemote_NoSelfIPAndNoCentralKeepsExisting(t *testing.T) {
	setOvnListenerActive(t, true)
	store := &fakeOvnCentralStore{}
	if got, ok := resolveOVNRemoteFromStore(store, "hv1", ""); ok {
		t.Fatalf("got %q, want keep existing ovn-remote", got)
	}
}
