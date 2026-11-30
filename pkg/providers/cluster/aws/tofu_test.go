package aws

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/storage/longhorn"
)

func TestToTFVarsLonghornSGRules(t *testing.T) {
	tests := []struct {
		name          string
		config        Config
		wantRuleCount int
		wantRuleKeys  []string
	}{
		{
			name: "no longhorn block omits SG rules",
			config: Config{
				Region:            "us-west-2",
				KubernetesVersion: "1.33",
				NodeGroups:        map[string]NodeGroup{"general": {Instance: "m5.xlarge"}},
			},
			wantRuleCount: 0,
		},
		{
			name: "longhorn explicitly enabled populates SG rules",
			config: Config{
				Region:            "us-west-2",
				KubernetesVersion: "1.33",
				NodeGroups:        map[string]NodeGroup{"general": {Instance: "m5.xlarge"}},
				Longhorn:          &longhorn.Config{Enabled: boolPtr(true)},
			},
			wantRuleCount: 2,
			wantRuleKeys:  []string{"longhorn_webhook_admission", "longhorn_webhook_conversion"},
		},
		{
			name: "longhorn disabled omits SG rules",
			config: Config{
				Region:            "us-west-2",
				KubernetesVersion: "1.33",
				NodeGroups:        map[string]NodeGroup{"general": {Instance: "m5.xlarge"}},
				Longhorn:          &longhorn.Config{Enabled: boolPtr(false)},
			},
			wantRuleCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := tt.config.toTFVars("test-project", "", nil, "")

			if len(vars.NodeSGAdditionalRules) != tt.wantRuleCount {
				t.Errorf("NodeSGAdditionalRules length = %d, want %d", len(vars.NodeSGAdditionalRules), tt.wantRuleCount)
			}

			for _, key := range tt.wantRuleKeys {
				rule, ok := vars.NodeSGAdditionalRules[key]
				if !ok {
					t.Errorf("NodeSGAdditionalRules missing key %q", key)
					continue
				}

				ruleMap, ok := rule.(map[string]any)
				if !ok {
					t.Errorf("NodeSGAdditionalRules[%q] is not map[string]any", key)
					continue
				}

				if ruleMap["protocol"] != "tcp" {
					t.Errorf("rule %q protocol = %v, want tcp", key, ruleMap["protocol"])
				}
				if ruleMap["type"] != "ingress" {
					t.Errorf("rule %q type = %v, want ingress", key, ruleMap["type"])
				}
				if ruleMap["source_cluster_security_group"] != true {
					t.Errorf("rule %q source_cluster_security_group = %v, want true", key, ruleMap["source_cluster_security_group"])
				}
			}
		})
	}
}

func TestToTFVarsClusterAutoscalerPodIdentity(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected bool
	}{
		{
			name:     "defaults to enabled when unset",
			config:   Config{Region: "us-west-2", NodeGroups: map[string]NodeGroup{"general": {Instance: "m5.xlarge"}}},
			expected: true,
		},
		{
			name:     "disabled when autoscaler explicitly disabled",
			config:   Config{Region: "us-west-2", NodeGroups: map[string]NodeGroup{"general": {Instance: "m5.xlarge"}}, ClusterAutoscaler: &ClusterAutoscalerConfig{Enabled: boolPtr(false)}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := tt.config.toTFVars("test-project", "", nil, "")
			if vars.EnableClusterAutoscalerPodIdentity != tt.expected {
				t.Errorf("EnableClusterAutoscalerPodIdentity = %v, want %v", vars.EnableClusterAutoscalerPodIdentity, tt.expected)
			}
		})
	}
}

func TestToTFVarsLonghornSGRulePorts(t *testing.T) {
	cfg := Config{
		Region:            "us-west-2",
		KubernetesVersion: "1.33",
		NodeGroups:        map[string]NodeGroup{"general": {Instance: "m5.xlarge"}},
		Longhorn:          &longhorn.Config{},
	}

	vars := cfg.toTFVars("test-project", "", nil, "")

	tests := []struct {
		ruleKey  string
		wantPort int
	}{
		{ruleKey: "longhorn_webhook_admission", wantPort: 9502},
		{ruleKey: "longhorn_webhook_conversion", wantPort: 9501},
	}

	for _, tt := range tests {
		t.Run(tt.ruleKey, func(t *testing.T) {
			rule, ok := vars.NodeSGAdditionalRules[tt.ruleKey]
			if !ok {
				t.Fatalf("missing rule %q", tt.ruleKey)
			}

			ruleMap := rule.(map[string]any)
			if ruleMap["from_port"] != tt.wantPort {
				t.Errorf("from_port = %v, want %d", ruleMap["from_port"], tt.wantPort)
			}
			if ruleMap["to_port"] != tt.wantPort {
				t.Errorf("to_port = %v, want %d", ruleMap["to_port"], tt.wantPort)
			}
		})
	}
}

func TestResolveNodeGroupDefaultsAMIs(t *testing.T) {
	nvidiaAMI := "AL2023_x86_64_NVIDIA"
	standardAMI := "AL2023_x86_64_STANDARD"
	customAMI := "AL2023_ARM_64_NVIDIA"

	tests := []struct {
		name     string
		input    map[string]NodeGroup
		expected map[string]*string // expected AMIType per node group name
	}{
		{
			name: "gpu node group without ami_type gets default NVIDIA AMI",
			input: map[string]NodeGroup{
				"gpu": {Instance: "g4dn.xlarge", GPU: true},
			},
			expected: map[string]*string{
				"gpu": &nvidiaAMI,
			},
		},
		{
			name: "gpu node group with explicit ami_type keeps it",
			input: map[string]NodeGroup{
				"gpu": {Instance: "g5g.xlarge", GPU: true, AMIType: &customAMI},
			},
			expected: map[string]*string{
				"gpu": &customAMI,
			},
		},
		{
			name: "non-gpu node group without ami_type gets default standard AMI",
			input: map[string]NodeGroup{
				"worker": {Instance: "m7i.xlarge"},
			},
			expected: map[string]*string{
				"worker": &standardAMI,
			},
		},
		{
			name: "non-gpu node group with explicit ami_type keeps it",
			input: map[string]NodeGroup{
				"worker": {Instance: "m7i.xlarge", AMIType: &customAMI},
			},
			expected: map[string]*string{
				"worker": &customAMI,
			},
		},
		{
			name: "mixed node groups resolved independently",
			input: map[string]NodeGroup{
				"worker": {Instance: "m7i.xlarge"},
				"gpu":    {Instance: "g4dn.xlarge", GPU: true},
			},
			expected: map[string]*string{
				"worker": &standardAMI,
				"gpu":    &nvidiaAMI,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := resolveNodeGroupDefaults(tt.input)

			for name, expectedAMI := range tt.expected {
				g, ok := result[name]
				if !ok {
					t.Errorf("node group %q missing from result", name)
					continue
				}
				switch {
				case expectedAMI == nil && g.AMIType != nil:
					t.Errorf("node group %q: expected no AMIType, got %q", name, *g.AMIType)
				case expectedAMI != nil && g.AMIType == nil:
					t.Errorf("node group %q: expected AMIType %q, got nil", name, *expectedAMI)
				case expectedAMI != nil && *g.AMIType != *expectedAMI:
					t.Errorf("node group %q: expected AMIType %q, got %q", name, *expectedAMI, *g.AMIType)
				}
			}
		})
	}

	t.Run("does not mutate input", func(t *testing.T) {
		original := map[string]NodeGroup{
			"gpu":    {Instance: "g4dn.xlarge", GPU: true},
			"worker": {Instance: "m7i.xlarge"},
		}
		resolveNodeGroupDefaults(original)
		if original["gpu"].AMIType != nil {
			t.Error("resolveNodeGroupDefaults mutated the gpu node group in the input map")
		}
		if original["worker"].AMIType != nil {
			t.Error("resolveNodeGroupDefaults mutated the worker node group in the input map")
		}
	})
}

func TestResolveNodeGroupGPUTaints(t *testing.T) {
	const gpuTaintKey = "nvidia.com/gpu"

	// countTaintsWithKey returns how many taints in the group use the given key.
	countTaintsWithKey := func(g NodeGroup, key string) int {
		n := 0
		for _, taint := range g.Taints {
			if taint.Key == key {
				n++
			}
		}
		return n
	}

	tests := []struct {
		name       string
		input      map[string]NodeGroup
		group      string
		wantGPU    *Taint // expected nvidia.com/gpu taint, or nil if none expected
		wantTaints int    // total taint count expected on the group
	}{
		{
			name: "gpu node group without taints gets the standard gpu taint",
			input: map[string]NodeGroup{
				"gpu": {Instance: "g4dn.xlarge", GPU: true},
			},
			group:      "gpu",
			wantGPU:    &Taint{Key: gpuTaintKey, Value: "true", Effect: "NO_SCHEDULE"},
			wantTaints: 1,
		},
		{
			name: "gpu node group with an existing gpu taint is left untouched",
			input: map[string]NodeGroup{
				"gpu": {Instance: "g4dn.xlarge", GPU: true, Taints: []Taint{
					{Key: gpuTaintKey, Value: "present", Effect: "NO_EXECUTE"},
				}},
			},
			group:      "gpu",
			wantGPU:    &Taint{Key: gpuTaintKey, Value: "present", Effect: "NO_EXECUTE"},
			wantTaints: 1,
		},
		{
			name: "gpu node group with an unrelated taint keeps it and gains the gpu taint",
			input: map[string]NodeGroup{
				"gpu": {Instance: "g4dn.xlarge", GPU: true, Taints: []Taint{
					{Key: "dedicated", Value: "ml", Effect: "NO_SCHEDULE"},
				}},
			},
			group:      "gpu",
			wantGPU:    &Taint{Key: gpuTaintKey, Value: "true", Effect: "NO_SCHEDULE"},
			wantTaints: 2,
		},
		{
			name: "non-gpu node group gets no taint",
			input: map[string]NodeGroup{
				"worker": {Instance: "m7i.xlarge"},
			},
			group:      "worker",
			wantGPU:    nil,
			wantTaints: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := resolveNodeGroupDefaults(tt.input)
			g := result[tt.group]

			if got := len(g.Taints); got != tt.wantTaints {
				t.Errorf("taint count = %d, want %d (taints: %+v)", got, tt.wantTaints, g.Taints)
			}

			if got := countTaintsWithKey(g, gpuTaintKey); got > 1 {
				t.Errorf("found %d %q taints, want at most 1", got, gpuTaintKey)
			}

			var gpuTaint *Taint
			for i := range g.Taints {
				if g.Taints[i].Key == gpuTaintKey {
					gpuTaint = &g.Taints[i]
					break
				}
			}
			switch {
			case tt.wantGPU == nil && gpuTaint != nil:
				t.Errorf("expected no %q taint, got %+v", gpuTaintKey, *gpuTaint)
			case tt.wantGPU != nil && gpuTaint == nil:
				t.Errorf("expected %q taint %+v, got none", gpuTaintKey, *tt.wantGPU)
			case tt.wantGPU != nil && *gpuTaint != *tt.wantGPU:
				t.Errorf("gpu taint = %+v, want %+v", *gpuTaint, *tt.wantGPU)
			}
		})
	}

	t.Run("does not mutate input taints", func(t *testing.T) {
		original := map[string]NodeGroup{
			"gpu": {Instance: "g4dn.xlarge", GPU: true, Taints: []Taint{
				{Key: "dedicated", Value: "ml", Effect: "NO_SCHEDULE"},
			}},
		}
		resolveNodeGroupDefaults(original)
		if got := len(original["gpu"].Taints); got != 1 {
			t.Errorf("input gpu node group taints mutated: len = %d, want 1", got)
		}
	})
}

func TestToTFVarsEnableIRSA(t *testing.T) {
	baseConfig := func() Config {
		return Config{
			Region:            "us-west-2",
			KubernetesVersion: "1.33",
			NodeGroups:        map[string]NodeGroup{"general": {Instance: "m5.xlarge"}},
		}
	}

	t.Run("unset omits the field so the upstream default applies", func(t *testing.T) {
		cfg := baseConfig()
		vars := cfg.toTFVars("test", "", nil, "")
		if vars.EnableIRSA != nil {
			t.Errorf("expected EnableIRSA to be nil when unset, got %v", *vars.EnableIRSA)
		}
	})

	t.Run("explicit false propagates through", func(t *testing.T) {
		cfg := baseConfig()
		cfg.EnableIRSA = boolPtr(false)
		vars := cfg.toTFVars("test", "", nil, "")
		if vars.EnableIRSA == nil {
			t.Fatal("expected EnableIRSA to be set, got nil")
		}
		if *vars.EnableIRSA != false {
			t.Errorf("expected EnableIRSA=false, got %v", *vars.EnableIRSA)
		}
	})

	t.Run("explicit true propagates through", func(t *testing.T) {
		cfg := baseConfig()
		cfg.EnableIRSA = boolPtr(true)
		vars := cfg.toTFVars("test", "", nil, "")
		if vars.EnableIRSA == nil {
			t.Fatal("expected EnableIRSA to be set, got nil")
		}
		if *vars.EnableIRSA != true {
			t.Errorf("expected EnableIRSA=true, got %v", *vars.EnableIRSA)
		}
	})
}

func TestToTFVarsExistingControlPlaneSubnetIDs(t *testing.T) {
	baseConfig := func() Config {
		return Config{
			Region:                   "us-west-2",
			KubernetesVersion:        "1.33",
			ExistingVPCID:            "vpc-1",
			ExistingPrivateSubnetIDs: []string{"subnet-a"},
			NodeGroups:               map[string]NodeGroup{"general": {Instance: "m5.xlarge"}},
		}
	}

	// controlPlaneSubnetIDs returns the existing_control_plane_subnet_ids key of the
	// tfvars JSON OpenTofu reads, or nil when the key is missing.
	controlPlaneSubnetIDs := func(t *testing.T, cfg Config) *[]string {
		t.Helper()
		raw, err := json.Marshal(cfg.toTFVars("test", "", nil, ""))
		if err != nil {
			t.Fatalf("marshal tfvars: %v", err)
		}
		var vars struct {
			IDs *[]string `json:"existing_control_plane_subnet_ids"`
		}
		if err := json.Unmarshal(raw, &vars); err != nil {
			t.Fatalf("unmarshal tfvars: %v", err)
		}
		return vars.IDs
	}

	t.Run("unset omits the field so the module uses the node subnets", func(t *testing.T) {
		if got := controlPlaneSubnetIDs(t, baseConfig()); got != nil {
			t.Errorf("expected existing_control_plane_subnet_ids to be omitted when unset, got %v", *got)
		}
	})

	t.Run("set propagates through", func(t *testing.T) {
		cfg := baseConfig()
		cfg.ExistingControlPlaneSubnetIDs = []string{"subnet-a", "subnet-b"}
		got := controlPlaneSubnetIDs(t, cfg)
		if got == nil || !slices.Equal(*got, []string{"subnet-a", "subnet-b"}) {
			t.Errorf("expected existing_control_plane_subnet_ids [subnet-a subnet-b], got %v", got)
		}
	})
}

func TestToTFVarsLonghornDiskLabel(t *testing.T) {
	const diskLabel = longhorn.CreateDefaultDiskLabel

	newCfg := func(dedicated bool, selector map[string]string) Config {
		return Config{
			Region:            "us-west-2",
			KubernetesVersion: "1.34",
			Longhorn:          &longhorn.Config{DedicatedNodes: dedicated, NodeSelector: selector},
			NodeGroups: map[string]NodeGroup{
				"storage": {Instance: "m7g.large", Labels: map[string]string{longhorn.NodeStorageLabel: "true"}},
				"user":    {Instance: "m7i.xlarge"},
			},
		}
	}

	t.Run("dedicated nodes injects disk label onto storage group only", func(t *testing.T) {
		cfg := newCfg(true, nil)
		vars := cfg.toTFVars("test", "", nil, "")
		if got := vars.NodeGroups["storage"].Labels[diskLabel]; got != "true" {
			t.Errorf("storage group %s = %q, want %q", diskLabel, got, "true")
		}
		if _, ok := vars.NodeGroups["user"].Labels[diskLabel]; ok {
			t.Errorf("user group must not get %s", diskLabel)
		}
	})

	t.Run("disk label not injected when dedicated_nodes is false", func(t *testing.T) {
		cfg := newCfg(false, nil)
		vars := cfg.toTFVars("test", "", nil, "")
		if _, ok := vars.NodeGroups["storage"].Labels[diskLabel]; ok {
			t.Errorf("no group should get %s when dedicated_nodes is false", diskLabel)
		}
	})

	t.Run("custom NodeSelector identifies the storage group", func(t *testing.T) {
		cfg := Config{
			Region:            "us-west-2",
			KubernetesVersion: "1.34",
			Longhorn:          &longhorn.Config{DedicatedNodes: true, NodeSelector: map[string]string{"pool": "lh"}},
			NodeGroups: map[string]NodeGroup{
				"storage": {Instance: "m7g.large", Labels: map[string]string{"pool": "lh"}},
				"user":    {Instance: "m7i.xlarge", Labels: map[string]string{longhorn.NodeStorageLabel: "true"}},
			},
		}
		vars := cfg.toTFVars("test", "", nil, "")
		if got := vars.NodeGroups["storage"].Labels[diskLabel]; got != "true" {
			t.Errorf("custom-selector storage group %s = %q, want %q", diskLabel, got, "true")
		}
		if _, ok := vars.NodeGroups["user"].Labels[diskLabel]; ok {
			t.Error("group not matching the custom selector must not get the disk label")
		}
	})

	t.Run("labels multiple storage groups, idempotent, literal wire value", func(t *testing.T) {
		cfg := Config{
			Region:            "us-west-2",
			KubernetesVersion: "1.34",
			Longhorn:          &longhorn.Config{DedicatedNodes: true},
			NodeGroups: map[string]NodeGroup{
				"storage-a": {Instance: "m7g.large", Labels: map[string]string{longhorn.NodeStorageLabel: "true"}},
				// already carries the disk label — injection must be idempotent
				"storage-b": {Instance: "m7g.large", Labels: map[string]string{
					longhorn.NodeStorageLabel:              "true",
					"node.longhorn.io/create-default-disk": "true",
				}},
			},
		}
		vars := cfg.toTFVars("test", "", nil, "")
		// literal wire value, both groups
		for _, g := range []string{"storage-a", "storage-b"} {
			if vars.NodeGroups[g].Labels["node.longhorn.io/create-default-disk"] != "true" {
				t.Errorf("%s missing create-default-disk=true, got %v", g, vars.NodeGroups[g].Labels)
			}
		}
	})

	t.Run("does not mutate the caller's node-group labels", func(t *testing.T) {
		cfg := newCfg(true, nil)
		if _, ok := cfg.NodeGroups["storage"].Labels[diskLabel]; ok {
			t.Fatal("precondition: input already has the disk label")
		}
		cfg.toTFVars("test", "", nil, "")
		// the original config's label map must be untouched (no aliasing)
		if _, ok := cfg.NodeGroups["storage"].Labels[diskLabel]; ok {
			t.Error("toTFVars mutated the caller's NodeGroup.Labels map")
		}
	})
}

func TestToTFVarsBackupBucket(t *testing.T) {
	c := &Config{Region: "us-east-1", KubernetesVersion: "1.30", NodeGroups: map[string]NodeGroup{}}

	t.Run("no spec leaves bucket disabled", func(t *testing.T) {
		v := c.toTFVars("proj", "", nil, "")
		if v.BackupBucketCreate {
			t.Fatal("expected BackupBucketCreate false")
		}
	})
	t.Run("spec enables bucket", func(t *testing.T) {
		v := c.toTFVars("proj", "", &cluster.BackupBucketSpec{Name: "b", Create: true, ForceDestroy: true}, "")
		if !v.BackupBucketCreate || v.BackupBucketName != "b" || !v.BackupBucketForceDestroy {
			t.Fatalf("bad tfvars: %+v", v)
		}
	})
	t.Run("spec retain (force destroy false)", func(t *testing.T) {
		v := c.toTFVars("proj", "", &cluster.BackupBucketSpec{Name: "b", Create: true, ForceDestroy: false}, "")
		if !v.BackupBucketCreate || v.BackupBucketName != "b" || v.BackupBucketForceDestroy {
			t.Fatalf("bad tfvars: %+v", v)
		}
	})
	t.Run("pod identity only, no bucket create", func(t *testing.T) {
		v := c.toTFVars("proj", "", &cluster.BackupBucketSpec{Name: "b", Create: false, PodIdentity: true}, "")
		if v.BackupBucketCreate || !v.BackupPodIdentityEnable || v.BackupBucketName != "b" {
			t.Fatalf("bad tfvars: %+v", v)
		}
	})
}

// Keep an unset pin off the wire so the module's null default applies; only
// the literal "latest" turns AMI tracking back on.
func TestToTFVarsAMIReleaseVersion(t *testing.T) {
	pinned := "1.34.11-20260923"
	cfg := Config{
		Region:            "us-west-2",
		KubernetesVersion: "1.34",
		NodeGroups: map[string]NodeGroup{
			"general": {Instance: "m5.xlarge"},
			"storage": {Instance: "m7g.large", AMIReleaseVersion: &pinned},
		},
	}

	raw, err := json.Marshal(cfg.toTFVars("test", "", nil, ""))
	if err != nil {
		t.Fatalf("marshal tfvars: %v", err)
	}
	var vars struct {
		NodeGroups map[string]map[string]any `json:"node_groups"`
	}
	if err := json.Unmarshal(raw, &vars); err != nil {
		t.Fatalf("unmarshal tfvars: %v", err)
	}

	if v, ok := vars.NodeGroups["general"]["ami_release_version"]; ok {
		t.Errorf("general: expected ami_release_version to be omitted when unset, got %v", v)
	}
	if got := vars.NodeGroups["storage"]["ami_release_version"]; got != pinned {
		t.Errorf("storage: expected ami_release_version %q, got %v", pinned, got)
	}
}

func TestToTFVarsNodeGroupAvailabilityZones(t *testing.T) {
	cfg := Config{
		Region:            "us-west-2",
		AvailabilityZones: []string{"us-west-2a", "us-west-2b"},
		NodeGroups: map[string]NodeGroup{
			"general": {Instance: "m5.xlarge"},
			"user-a":  {Instance: "m5.xlarge", AvailabilityZones: []string{"us-west-2a"}},
		},
	}

	raw, err := json.Marshal(cfg.toTFVars("test", "", nil, ""))
	if err != nil {
		t.Fatalf("marshal tfvars: %v", err)
	}
	var vars struct {
		NodeGroups map[string]map[string]any `json:"node_groups"`
	}
	if err := json.Unmarshal(raw, &vars); err != nil {
		t.Fatalf("unmarshal tfvars: %v", err)
	}

	if v, ok := vars.NodeGroups["general"]["availability_zones"]; ok {
		t.Errorf("general: expected availability_zones to be omitted when unset, got %v", v)
	}
	got, _ := vars.NodeGroups["user-a"]["availability_zones"].([]any)
	if len(got) != 1 || got[0] != "us-west-2a" {
		t.Errorf("user-a: expected availability_zones [us-west-2a], got %v", vars.NodeGroups["user-a"]["availability_zones"])
	}
}

func TestToTFVarsNetworkPolicy(t *testing.T) {
	nodeGroups := map[string]NodeGroup{"general": {Instance: "m5.xlarge"}}
	tests := []struct {
		name              string
		networkPolicy     *NetworkPolicyConfig
		expectedEnabled   bool
		expectedEventLogs bool
	}{
		{
			name:            "enforcement on by default",
			networkPolicy:   nil,
			expectedEnabled: true,
		},
		{
			name:            "enforcement explicitly disabled",
			networkPolicy:   &NetworkPolicyConfig{Enabled: boolPtr(false)},
			expectedEnabled: false,
		},
		{
			name:              "event logs on",
			networkPolicy:     &NetworkPolicyConfig{EventLogs: true},
			expectedEnabled:   true,
			expectedEventLogs: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{Region: "us-west-2", NodeGroups: nodeGroups, NetworkPolicy: tt.networkPolicy}
			vars := cfg.toTFVars("test-project", "", nil, "")
			if vars.NetworkPolicyEnabled != tt.expectedEnabled {
				t.Errorf("NetworkPolicyEnabled = %v, want %v", vars.NetworkPolicyEnabled, tt.expectedEnabled)
			}
			if vars.NetworkPolicyEventLogs != tt.expectedEventLogs {
				t.Errorf("NetworkPolicyEventLogs = %v, want %v", vars.NetworkPolicyEventLogs, tt.expectedEventLogs)
			}

			// Both values must always be emitted: with omitempty, a false
			// network_policy_enabled would be dropped and the template's true
			// default would turn enforcement back on.
			raw, err := json.Marshal(vars)
			if err != nil {
				t.Fatalf("marshal TFVars: %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal TFVars: %v", err)
			}
			for _, key := range []string{"network_policy_enabled", "network_policy_event_logs"} {
				if _, ok := decoded[key]; !ok {
					t.Errorf("TFVars JSON is missing %q", key)
				}
			}
		})
	}
}

// TestMainTFNetworkPolicyWiring reads the embedded main.tf and checks that each
// network policy variable reaches the right module input. The module defaults
// vpc_cni_network_policy_enabled to false, so a dropped, hardcoded or swapped
// line here silently turns enforcement off.
func TestMainTFNetworkPolicyWiring(t *testing.T) {
	mainTF, err := tofuTemplates.ReadFile("templates/main.tf")
	if err != nil {
		t.Fatalf("read embedded templates/main.tf: %v", err)
	}

	tests := []struct {
		moduleInput string
		variable    string
	}{
		{moduleInput: "vpc_cni_network_policy_enabled", variable: "network_policy_enabled"},
		{moduleInput: "vpc_cni_network_policy_event_logs", variable: "network_policy_event_logs"},
	}

	for _, tt := range tests {
		t.Run(tt.moduleInput, func(t *testing.T) {
			re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(tt.moduleInput) + `\s*=\s*(\S+)\s*$`)
			m := re.FindAllSubmatch(mainTF, -1)
			if len(m) != 1 {
				t.Fatalf("expected exactly one %s assignment in templates/main.tf, found %d", tt.moduleInput, len(m))
			}
			if got, want := string(m[0][1]), "var."+tt.variable; got != want {
				t.Fatalf("%s = %s, want %s", tt.moduleInput, got, want)
			}
		})
	}
}
