package aws

import (
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/storage/longhorn"
)

const (
	// gp3 baseline performance. AWS rejects lower values.
	gp3MinIOPS       = 3000
	gp3MinThroughput = 125

	// ioMinIOPS is the EBS CSI driver's minimum IOPS for io1 and io2. Unless
	// allowAutoIOPSPerGBIncrease is set, the driver passes lower values to
	// AWS, which rejects them when a PVC is provisioned.
	ioMinIOPS = 100
)

// validateEBSConfig checks the ebs block. Upper limits on IOPS and throughput
// are left to AWS, which raises them from time to time.
func validateEBSConfig(c *Config) error {
	if c.EBS == nil {
		return nil
	}
	e := c.EBS
	volumeType := c.EBSVolumeType()

	if !slices.Contains(validEBSVolumeTypes, volumeType) {
		return fmt.Errorf("ebs.type: invalid volume type %q (must be one of: %v)", volumeType, validEBSVolumeTypes)
	}

	if e.IOPS != nil {
		switch volumeType {
		case "gp3":
			if *e.IOPS < gp3MinIOPS {
				return fmt.Errorf("ebs.iops: %d is below the gp3 baseline of %d", *e.IOPS, gp3MinIOPS)
			}
		case "io1", "io2":
			if *e.IOPS < ioMinIOPS {
				return fmt.Errorf("ebs.iops: %d is below the %s minimum of %d", *e.IOPS, volumeType, ioMinIOPS)
			}
		default:
			return fmt.Errorf("ebs.iops: not supported for volume type %q (only gp3, io1 and io2)", volumeType)
		}
	} else if volumeType == "io1" || volumeType == "io2" {
		return fmt.Errorf("ebs.iops: required for volume type %q", volumeType)
	}

	if e.Throughput != nil {
		if volumeType != "gp3" {
			return fmt.Errorf("ebs.throughput: not supported for volume type %q (only gp3)", volumeType)
		}
		if *e.Throughput < gp3MinThroughput {
			return fmt.Errorf("ebs.throughput: %d MiB/s is below the gp3 baseline of %d MiB/s", *e.Throughput, gp3MinThroughput)
		}
	}

	if e.KMSKeyARN != "" && !kmsKeyARNPattern.MatchString(e.KMSKeyARN) {
		return fmt.Errorf("ebs.kms_key_arn: %q is not a KMS key ARN (arn:<partition>:kms:<region>:<account>:key/<key-id>); alias ARNs are not supported", e.KMSKeyARN)
	}

	name := c.EBSStorageClassName()
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("ebs.storage_class_name: %q is not a valid StorageClass name: %v", name, errs)
	}
	if name == longhorn.StorageClassName {
		return fmt.Errorf("ebs.storage_class_name: %q is reserved for Longhorn", name)
	}
	if c.EFS != nil && c.EFS.Enabled && name == c.EFSStorageClassName() {
		return fmt.Errorf("ebs.storage_class_name: %q is already used by the EFS StorageClass", name)
	}

	return nil
}

// ebsCSIKMSKeyARNs returns the configured keys the EBS CSI driver must be
// granted: ebs_kms_key_arns plus the StorageClass's ebs.kms_key_arn, so a
// key set only on the class still works.
func (c *Config) ebsCSIKMSKeyARNs() []string {
	if c.EBS == nil || c.EBS.KMSKeyARN == "" {
		return c.EBSKMSKeyARNs
	}
	return mergeKMSKeyARNs(c.EBSKMSKeyARNs, []string{c.EBS.KMSKeyARN})
}
