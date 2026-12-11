package aws

import (
	"slices"
	"strings"
	"testing"
)

func intPtr(v int) *int { return &v }

func TestEBSDefaults(t *testing.T) {
	tests := []struct {
		name     string
		ebs      *EBSConfig
		wantType string
		wantName string
	}{
		{name: "no ebs block", ebs: nil, wantType: "gp3", wantName: "gp3"},
		{name: "empty ebs block", ebs: &EBSConfig{}, wantType: "gp3", wantName: "gp3"},
		{name: "name follows type", ebs: &EBSConfig{Type: "io2"}, wantType: "io2", wantName: "io2"},
		{name: "gp2 resolves to the EKS gp2 class", ebs: &EBSConfig{Type: "gp2"}, wantType: "gp2", wantName: "gp2"},
		{name: "explicit name", ebs: &EBSConfig{StorageClassName: "fast"}, wantType: "gp3", wantName: "fast"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{EBS: tt.ebs}
			if got := c.EBSVolumeType(); got != tt.wantType {
				t.Errorf("EBSVolumeType() = %q, want %q", got, tt.wantType)
			}
			if got := c.EBSStorageClassName(); got != tt.wantName {
				t.Errorf("EBSStorageClassName() = %q, want %q", got, tt.wantName)
			}
		})
	}
}

func TestValidateEBSConfig(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		wantErr string
	}{
		{name: "no ebs block", cfg: &Config{}},
		{name: "gp3 with iops and throughput", cfg: &Config{EBS: &EBSConfig{Type: "gp3", IOPS: intPtr(6000), Throughput: intPtr(250)}}},
		{name: "gp2", cfg: &Config{EBS: &EBSConfig{Type: "gp2"}}},
		{name: "io2 with iops", cfg: &Config{EBS: &EBSConfig{Type: "io2", IOPS: intPtr(10000)}}},
		{name: "st1", cfg: &Config{EBS: &EBSConfig{Type: "st1"}}},
		{name: "kms key", cfg: &Config{EBS: &EBSConfig{KMSKeyARN: testCMKARN}}},
		{name: "unknown type", cfg: &Config{EBS: &EBSConfig{Type: "standard"}}, wantErr: "ebs.type"},
		{name: "gp3 iops below baseline", cfg: &Config{EBS: &EBSConfig{IOPS: intPtr(1000)}}, wantErr: "baseline"},
		{name: "gp3 throughput below baseline", cfg: &Config{EBS: &EBSConfig{Throughput: intPtr(100)}}, wantErr: "baseline"},
		{name: "iops on gp2", cfg: &Config{EBS: &EBSConfig{Type: "gp2", IOPS: intPtr(3000)}}, wantErr: "ebs.iops: not supported"},
		{name: "io1 without iops", cfg: &Config{EBS: &EBSConfig{Type: "io1"}}, wantErr: "ebs.iops: required"},
		{name: "io2 zero iops", cfg: &Config{EBS: &EBSConfig{Type: "io2", IOPS: intPtr(0)}}, wantErr: "below the io2 minimum"},
		{name: "io1 iops below driver minimum", cfg: &Config{EBS: &EBSConfig{Type: "io1", IOPS: intPtr(99)}}, wantErr: "below the io1 minimum of 100"},
		{name: "io2 iops at driver minimum", cfg: &Config{EBS: &EBSConfig{Type: "io2", IOPS: intPtr(100)}}},
		{name: "throughput on io2", cfg: &Config{EBS: &EBSConfig{Type: "io2", IOPS: intPtr(1000), Throughput: intPtr(500)}}, wantErr: "ebs.throughput: not supported"},
		{name: "kms alias", cfg: &Config{EBS: &EBSConfig{KMSKeyARN: "arn:aws:kms:us-west-2:123456789012:alias/ebs"}}, wantErr: "ebs.kms_key_arn"},
		{name: "invalid class name", cfg: &Config{EBS: &EBSConfig{StorageClassName: "Fast_SSD"}}, wantErr: "not a valid StorageClass name"},
		{name: "longhorn name", cfg: &Config{EBS: &EBSConfig{StorageClassName: "longhorn"}}, wantErr: "reserved for Longhorn"},
		{
			name:    "efs name clash",
			cfg:     &Config{EFS: &EFSConfig{Enabled: true}, EBS: &EBSConfig{StorageClassName: defaultEFSStorageClassName}},
			wantErr: "EFS StorageClass",
		},
		{
			name: "efs name with efs disabled",
			cfg:  &Config{EFS: &EFSConfig{Enabled: false}, EBS: &EBSConfig{StorageClassName: defaultEFSStorageClassName}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateEBSConfig(tt.cfg)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateEBSConfig() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateEBSConfig() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestEBSCSIKMSKeyARNs(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		want []string
	}{
		{name: "none", cfg: &Config{}, want: nil},
		{name: "list only", cfg: &Config{EBSKMSKeyARNs: []string{testOtherARN}}, want: []string{testOtherARN}},
		{name: "class key only", cfg: &Config{EBS: &EBSConfig{KMSKeyARN: testCMKARN}}, want: []string{testCMKARN}},
		{
			name: "class key added to list",
			cfg:  &Config{EBSKMSKeyARNs: []string{testOtherARN}, EBS: &EBSConfig{KMSKeyARN: testCMKARN}},
			want: []string{testOtherARN, testCMKARN},
		},
		{
			name: "class key already listed",
			cfg:  &Config{EBSKMSKeyARNs: []string{testCMKARN}, EBS: &EBSConfig{KMSKeyARN: testCMKARN}},
			want: []string{testCMKARN},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.ebsCSIKMSKeyARNs(); !slices.Equal(got, tt.want) {
				t.Errorf("ebsCSIKMSKeyARNs() = %v, want %v", got, tt.want)
			}
		})
	}
}
