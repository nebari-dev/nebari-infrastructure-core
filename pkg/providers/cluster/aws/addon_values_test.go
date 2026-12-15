package aws

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-exec/tfexec"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/storage/longhorn"
)

func TestBuildAddonValues(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		outputs addonOutputs
		want    map[string]any
	}{
		{
			name:    "defaults",
			cfg:     &Config{Region: "us-west-2", KubernetesVersion: "1.34"},
			outputs: addonOutputs{vpcID: "vpc-1"},
			want: map[string]any{
				"provider":               "aws",
				"clusterName":            "nebari",
				"region":                 "us-west-2",
				"kubernetesVersion":      "1.34",
				"vpcId":                  "vpc-1",
				"loadBalancerController": true,
				"clusterAutoscaler":      true,
				"ebs":                    map[string]any{"storageClassName": "gp3", "type": "gp3", "default": true},
			},
		},
		{
			name: "ebs settings, efs and gpu",
			cfg: &Config{
				Region: "eu-west-1",
				EBS:    &EBSConfig{Type: "io2", IOPS: intPtr(4000), KMSKeyARN: "arn:aws:kms:key", StorageClassName: "fast"},
				EFS:    &EFSConfig{Enabled: true},
				NodeGroups: map[string]NodeGroup{
					"gpu": {GPU: true, Taints: []Taint{{Key: "team", Value: "ml", Effect: "NO_SCHEDULE"}}},
				},
			},
			outputs: addonOutputs{vpcID: "vpc-2", efsID: "fs-1"},
			want: map[string]any{
				"provider":               "aws",
				"clusterName":            "nebari",
				"region":                 "eu-west-1",
				"vpcId":                  "vpc-2",
				"loadBalancerController": true,
				"clusterAutoscaler":      true,
				"ebs": map[string]any{
					"storageClassName": "fast", "type": "io2", "iops": float64(4000), "kmsKeyId": "arn:aws:kms:key", "default": true,
				},
				"efs": map[string]any{"id": "fs-1", "storageClassName": "efs-sc"},
				"gpu": map[string]any{
					"enabled": true,
					"tolerations": []any{
						map[string]any{"key": "team", "operator": "Equal", "value": "ml", "effect": "NoSchedule"},
					},
				},
			},
		},
		{
			name: "add-ons turned off in config",
			cfg: &Config{
				Region:                    "us-west-2",
				AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{Enabled: boolPtr(false)},
				ClusterAutoscaler:         &ClusterAutoscalerConfig{Enabled: boolPtr(false)},
			},
			want: map[string]any{
				"provider":               "aws",
				"clusterName":            "nebari",
				"region":                 "us-west-2",
				"loadBalancerController": false,
				"clusterAutoscaler":      false,
				"ebs":                    map[string]any{"storageClassName": "gp3", "type": "gp3", "default": true},
			},
		},
		{
			name:    "longhorn is the default class",
			cfg:     &Config{Region: "us-west-2", Longhorn: &longhorn.Config{}},
			outputs: addonOutputs{vpcID: "vpc-1"},
			want: map[string]any{
				"provider":               "aws",
				"clusterName":            "nebari",
				"region":                 "us-west-2",
				"vpcId":                  "vpc-1",
				"loadBalancerController": true,
				"clusterAutoscaler":      true,
				"ebs":                    map[string]any{"storageClassName": "gp3", "type": "gp3", "default": false},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The chart reads the values as JSON, so compare what they marshal to.
			raw, err := json.Marshal(buildAddonValues("nebari", tt.cfg, tt.outputs))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("addon values mismatch\n got: %v\nwant: %v", got, tt.want)
			}
		})
	}
}

func TestStringOutput(t *testing.T) {
	outputs := map[string]tfexec.OutputMeta{
		"vpc_id": {Value: json.RawMessage(`"vpc-1"`)},
		"empty":  {Value: json.RawMessage(`""`)},
		"number": {Value: json.RawMessage(`3`)},
	}
	tests := []struct {
		name    string
		output  string
		want    string
		wantErr string
	}{
		{name: "present", output: "vpc_id", want: "vpc-1"},
		{name: "missing", output: "efs_id", wantErr: "not found"},
		{name: "empty", output: "empty", wantErr: "is empty"},
		{name: "not a string", output: "number", wantErr: "failed to unmarshal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := stringOutput(outputs, tt.output)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRecordAddonOutputs(t *testing.T) {
	outputs := map[string]tfexec.OutputMeta{
		"vpc_id": {Value: json.RawMessage(`"vpc-1"`)},
		"efs_id": {Value: json.RawMessage(`"fs-1"`)},
	}
	tests := []struct {
		name    string
		cfg     *Config
		outputs map[string]tfexec.OutputMeta
		want    addonOutputs
		wantErr bool
	}{
		{name: "load balancer controller only", cfg: &Config{Region: "r"}, outputs: outputs, want: addonOutputs{vpcID: "vpc-1"}},
		{name: "with efs", cfg: &Config{Region: "r", EFS: &EFSConfig{Enabled: true}}, outputs: outputs, want: addonOutputs{vpcID: "vpc-1", efsID: "fs-1"}},
		{
			name:    "controller off needs no vpc id",
			cfg:     &Config{Region: "r", AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{Enabled: boolPtr(false)}},
			outputs: map[string]tfexec.OutputMeta{},
			want:    addonOutputs{},
		},
		{name: "missing vpc id", cfg: &Config{Region: "r"}, outputs: map[string]tfexec.OutputMeta{}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewProvider()
			err := p.recordAddonOutputs(context.Background(), "nebari", tt.cfg, tt.outputs)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := p.addonOutputs[kubeconfigCacheKey{projectName: "nebari", region: "r"}]
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
