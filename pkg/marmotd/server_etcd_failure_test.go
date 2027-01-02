package marmotd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
	"github.com/takara9/marmot/pkg/virt"
	etcd "go.etcd.io/etcd/client/v3"
)

func TestSyncServerResourcesSkipsWhenEtcdReadTimesOut(t *testing.T) {
	cli, err := etcd.New(etcd.Config{Endpoints: []string{"127.0.0.1:1"}})
	if err != nil {
		t.Fatalf("etcd.New() error = %v", err)
	}
	defer func() { _ = cli.Close() }()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	m := &Marmot{Db: &db.Database{Cli: cli, Ctx: ctx}}

	if _, err := m.Db.GetServerById("srv01"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("GetServerById() error = %v, want deadline exceeded", err)
	}
	// エラーを返すと、コントローラーがサーバーを ERROR に更新する
	if err := m.SyncServerResourcesManage("srv01"); err != nil {
		t.Fatalf("SyncServerResourcesManage() error = %v, want nil", err)
	}
}

func TestJudgeErrorRecovery(t *testing.T) {
	etcdFailure := etcdReadFailureMessagePrefix + "context deadline exceeded"
	tests := []struct {
		name    string
		message string
		state   virt.DomainState
		err     error
		want    bool
		wantErr bool
	}{
		{name: "etcd read failure with running VM", message: etcdFailure, state: virt.DomainStateRunning, want: true},
		{name: "stopped VM stays ERROR", message: etcdFailure, state: virt.DomainStateStopped},
		{name: "other ERROR cause stays ERROR", message: "サーバーの停止に失敗: etcd get failed: context deadline exceeded", state: virt.DomainStateRunning},
		{name: "libvirt failure is reported", message: etcdFailure, err: errors.New("libvirt down"), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sv := api.Server{
				Metadata: api.Metadata{InstanceName: util.StringPtr("vm1")},
				Status:   &api.Status{StatusCode: db.SERVER_ERROR, Message: util.StringPtr(tc.message)},
			}
			getState := func(string) (virt.DomainState, error) { return tc.state, tc.err }
			got, err := judgeErrorRecovery(getState, sv)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("judgeErrorRecovery() = %v, %v; want %v, wantErr %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
