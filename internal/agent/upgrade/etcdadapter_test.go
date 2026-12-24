package upgrade

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/api/common"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
)

// etcdAPI answers the two calls about etcd as one machine's Talos does; any
// other call panics. It stands in for the machine, not for the adapter: the
// client above it is Talos's own.
type etcdAPI struct {
	machineapi.MachineServiceClient
	status             []*machineapi.EtcdStatus
	alarms             []*machineapi.EtcdAlarm
	statusErr, alarmsE error
	asked              []string
}

func (a *etcdAPI) node(ctx context.Context) {
	md, _ := metadata.FromOutgoingContext(ctx)
	// A call that names no machine goes to whichever answers: it is "" here.
	a.asked = append(a.asked, strings.Join(md.Get("node"), ","))
}

func (a *etcdAPI) EtcdStatus(ctx context.Context, _ *emptypb.Empty, _ ...grpc.CallOption) (*machineapi.EtcdStatusResponse, error) {
	a.node(ctx)
	if a.statusErr != nil {
		return nil, a.statusErr
	}
	return &machineapi.EtcdStatusResponse{Messages: a.status}, nil
}

func (a *etcdAPI) EtcdAlarmList(ctx context.Context, _ *emptypb.Empty, _ ...grpc.CallOption) (*machineapi.EtcdAlarmListResponse, error) {
	a.node(ctx)
	if a.alarmsE != nil {
		return nil, a.alarmsE
	}
	return &machineapi.EtcdAlarmListResponse{Messages: a.alarms}, nil
}

// A control plane is restarted only over an etcd that is sound. Its member
// is sound when it answers with a leader, no error, a vote of its own, and
// no alarm anywhere in the cluster; whatever cannot be read is not sound.
func TestAnEtcdMemberIsHealthyOnlyWhenEverythingOfItIs(t *testing.T) {
	sound := func() *machineapi.EtcdStatus {
		return &machineapi.EtcdStatus{MemberStatus: &machineapi.EtcdMemberStatus{MemberId: 7, Leader: 9, RaftIndex: 100, RaftAppliedIndex: 100}}
	}
	with := func(f func(*machineapi.EtcdMemberStatus)) []*machineapi.EtcdStatus {
		s := sound()
		f(s.MemberStatus)
		return []*machineapi.EtcdStatus{s}
	}
	quiet := []*machineapi.EtcdAlarm{{}}
	noSpace := []*machineapi.EtcdMemberAlarm{{MemberId: 9, Alarm: machineapi.EtcdMemberAlarm_NOSPACE}}
	for _, tc := range []struct {
		name          string
		api           etcdAPI
		healthy, fail bool
	}{
		{name: "sound", api: etcdAPI{status: []*machineapi.EtcdStatus{sound()}, alarms: quiet}, healthy: true},
		{name: "sound, and the list of alarms is empty", api: etcdAPI{status: []*machineapi.EtcdStatus{sound()}}, healthy: true},
		{name: "no leader", api: etcdAPI{status: with(func(m *machineapi.EtcdMemberStatus) { m.Leader = 0 }), alarms: quiet}},
		{name: "an error of its own", api: etcdAPI{status: with(func(m *machineapi.EtcdMemberStatus) { m.Errors = []string{"etcdserver: no leader"} }), alarms: quiet}},
		{name: "a learner", api: etcdAPI{status: with(func(m *machineapi.EtcdMemberStatus) { m.IsLearner = true }), alarms: quiet}},
		{name: "no status in the answer", api: etcdAPI{status: []*machineapi.EtcdStatus{{Metadata: &common.Metadata{}}}, alarms: quiet}},
		{name: "an empty answer", api: etcdAPI{alarms: quiet}},
		{name: "two answers for one machine", api: etcdAPI{status: []*machineapi.EtcdStatus{sound(), sound()}, alarms: quiet}},
		{name: "another member's alarm", api: etcdAPI{status: []*machineapi.EtcdStatus{sound()}, alarms: []*machineapi.EtcdAlarm{{MemberAlarms: noSpace}}}},
		{name: "an alarm in the second message", api: etcdAPI{status: []*machineapi.EtcdStatus{sound()}, alarms: []*machineapi.EtcdAlarm{{}, {MemberAlarms: noSpace}}}},
		{name: "the status is not read", api: etcdAPI{statusErr: errors.New("connection refused"), alarms: quiet}, fail: true},
		{name: "the alarms are not read", api: etcdAPI{status: []*machineapi.EtcdStatus{sound()}, alarmsE: errors.New("connection refused")}, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &talos{c: &client.Client{MachineClient: &tc.api}}
			healthy, err := adapter.EtcdMemberHealthy(context.Background(), "10.0.0.11")
			if healthy != tc.healthy || (err != nil) != tc.fail {
				t.Errorf("healthy %v, error %v; want healthy %v, an error: %v", healthy, err, tc.healthy, tc.fail)
			}
			for _, a := range tc.api.asked {
				if a != "10.0.0.11" {
					t.Errorf("asked %q, want only the machine 10.0.0.11", a)
				}
			}
			if len(tc.api.asked) == 0 {
				t.Error("nothing was asked")
			}
		})
	}
}
