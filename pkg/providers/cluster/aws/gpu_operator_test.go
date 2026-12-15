package aws

import (
	"reflect"
	"testing"
)

func TestHasGPUNodeGroups(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want bool
	}{
		{
			name: "empty config",
			cfg:  Config{},
			want: false,
		},
		{
			name: "no gpu node groups",
			cfg:  Config{NodeGroups: map[string]NodeGroup{"user": {Instance: "m7i.xlarge"}}},
			want: false,
		},
		{
			name: "mixed cpu and gpu node groups",
			cfg: Config{NodeGroups: map[string]NodeGroup{
				"user": {Instance: "m7i.xlarge"},
				"gpu":  {Instance: "g4dn.2xlarge", GPU: true},
			}},
			want: true,
		},
		{
			name: "only a gpu node group",
			cfg: Config{NodeGroups: map[string]NodeGroup{
				"gpu": {Instance: "g4dn.2xlarge", GPU: true},
			}},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.HasGPUNodeGroups(); got != tt.want {
				t.Errorf("HasGPUNodeGroups() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGPUNodeGroupTolerations(t *testing.T) {
	tenant := func(team string) Taint {
		return Taint{Key: "tenant.nebari.dev/group", Value: team, Effect: "NO_SCHEDULE"}
	}
	equal := func(key, value, effect string) any {
		return toleration(key, "Equal", value, effect)
	}

	tests := []struct {
		name       string
		nodeGroups map[string]NodeGroup
		// want is the tolerations for the taints the GPU node groups add to
		// NIC's own; nil means there are none.
		want []any
	}{
		{
			name:       "no gpu node groups",
			nodeGroups: map[string]NodeGroup{"user": {Instance: "m7i.xlarge", Taints: []Taint{tenant("a")}}},
			want:       nil,
		},
		{
			name:       "gpu node group with only the default taint",
			nodeGroups: map[string]NodeGroup{"gpu": {Instance: "g4dn.xlarge", GPU: true}},
			want:       nil,
		},
		{
			name: "explicit nvidia.com/gpu NoSchedule taint is already tolerated",
			nodeGroups: map[string]NodeGroup{"gpu": {Instance: "g4dn.xlarge", GPU: true, Taints: []Taint{
				{Key: gpuTaintKey, Value: "present", Effect: "NO_SCHEDULE"},
			}}},
			want: nil,
		},
		{
			name: "tainted gpu node group",
			nodeGroups: map[string]NodeGroup{
				"team-a":     {Instance: "m6i.4xlarge", Taints: []Taint{tenant("a")}},
				"team-a-gpu": {Instance: "g6.12xlarge", GPU: true, Taints: []Taint{tenant("a")}},
			},
			want: []any{equal("tenant.nebari.dev/group", "a", "NoSchedule")},
		},
		{
			name: "several gpu node groups, sorted and deduplicated, cpu taints ignored",
			nodeGroups: map[string]NodeGroup{
				"team-b-gpu": {Instance: "g6.4xlarge", GPU: true, Taints: []Taint{tenant("b")}},
				"team-a-gpu": {Instance: "g6.12xlarge", GPU: true, Taints: []Taint{tenant("a")}},
				"team-a-big": {Instance: "p5.4xlarge", GPU: true, Taints: []Taint{tenant("a")}},
				"storage": {Instance: "m7g.large", Taints: []Taint{
					{Key: "node.longhorn.io/storage", Value: "true", Effect: "NO_SCHEDULE"},
				}},
			},
			want: []any{
				equal("tenant.nebari.dev/group", "a", "NoSchedule"),
				equal("tenant.nebari.dev/group", "b", "NoSchedule"),
			},
		},
		{
			name: "taint without a value",
			nodeGroups: map[string]NodeGroup{"gpu": {Instance: "g5.xlarge", GPU: true, Taints: []Taint{
				{Key: "dedicated", Effect: "NO_SCHEDULE"},
			}}},
			want: []any{equal("dedicated", "", "NoSchedule")},
		},
		{
			name: "nvidia.com/gpu taint with another effect, and other effects",
			nodeGroups: map[string]NodeGroup{"gpu": {Instance: "g5.xlarge", GPU: true, Taints: []Taint{
				{Key: gpuTaintKey, Value: "true", Effect: "NO_EXECUTE"},
				{Key: "dedicated", Value: "ml", Effect: "PREFER_NO_SCHEDULE"},
			}}},
			want: []any{
				equal("dedicated", "ml", "PreferNoSchedule"),
				equal(gpuTaintKey, "true", "NoExecute"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := gpuNodeGroupTolerations(&Config{NodeGroups: tt.nodeGroups})

			if tt.want == nil {
				if len(got) != 0 {
					t.Errorf("expected no tolerations, got %v", got)
				}
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("tolerations = %v, want %v", got, tt.want)
			}
		})
	}
}
