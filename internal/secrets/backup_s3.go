package secrets

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Backup storage providers supported by Restic offsite backups.
// Restic's S3 backend requires AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, and AWS_DEFAULT_REGION
// regardless of whether the target is Cloudflare R2 or another S3-compatible provider.
const (
	BackupProviderCloudflareR2 = "cloudflare-r2"
	BackupProviderS3Compatible = "s3-compatible"
)

var (
	r2AccountIDRE = regexp.MustCompile(`^[a-fA-F0-9]{16,64}$`)
	r2BucketRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
)

// BackupStorageInput holds operator inputs for configuring the offsite Restic S3 bucket.
type BackupStorageInput struct {
	Provider        string
	R2AccountID     string
	R2Bucket        string
	S3BaseURL       string
	AccessKeyID     string
	SecretAccessKey string
	Region          string
}

// BackupStorageResolved holds the normalized Restic S3 settings derived from BackupStorageInput.
type BackupStorageResolved struct {
	BaseURL         string
	AccessKeyID     string
	SecretAccessKey string
	Region          string
}

// IsValidR2AccountID reports whether s matches a Cloudflare account ID (16-64 hex characters).
func IsValidR2AccountID(s string) bool {
	return r2AccountIDRE.MatchString(strings.TrimSpace(s))
}

// IsValidR2Bucket reports whether s matches a valid Cloudflare R2 bucket name.
func IsValidR2Bucket(s string) bool {
	return r2BucketRE.MatchString(strings.TrimSpace(s))
}

// IsValidS3BaseURL reports whether raw is a valid Restic s3:https://.../<bucket> base URL.
func IsValidS3BaseURL(raw string) bool {
	v := strings.TrimRight(strings.TrimSpace(raw), "/")
	if !strings.HasPrefix(v, "s3:") {
		return false
	}
	u, err := url.Parse(strings.TrimPrefix(v, "s3:"))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if strings.Contains(v, "example.com") || strings.Contains(v, "replace-") {
		return false
	}
	return strings.Trim(u.Path, "/") != ""
}

func validateCleanValue(label, v string) error {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return fmt.Errorf("%s is required", label)
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") || strings.Contains(trimmed, "replace-") || strings.Contains(trimmed, "example.com") {
		return fmt.Errorf("%s contains invalid or placeholder value", label)
	}
	return nil
}

// ResolveBackupStorage validates and normalizes Restic S3 configuration for Cloudflare R2 or a generic S3 endpoint.
func ResolveBackupStorage(in BackupStorageInput) (BackupStorageResolved, error) {
	keyID := strings.TrimSpace(in.AccessKeyID)
	secret := strings.TrimSpace(in.SecretAccessKey)
	if err := validateCleanValue("AWS_ACCESS_KEY_ID", keyID); err != nil {
		return BackupStorageResolved{}, err
	}
	if err := validateCleanValue("AWS_SECRET_ACCESS_KEY", secret); err != nil {
		return BackupStorageResolved{}, err
	}
	if keyID == secret {
		return BackupStorageResolved{}, errors.New("AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY must be distinct values")
	}

	prov := strings.ToLower(strings.TrimSpace(in.Provider))
	switch prov {
	case "", BackupProviderCloudflareR2, "r2":
		acct := strings.ToLower(strings.TrimSpace(in.R2AccountID))
		if !IsValidR2AccountID(acct) {
			return BackupStorageResolved{}, errors.New("Cloudflare Account ID must be 16-64 hexadecimal characters")
		}
		bucket := strings.TrimSpace(in.R2Bucket)
		if !IsValidR2Bucket(bucket) {
			return BackupStorageResolved{}, errors.New("Cloudflare R2 bucket name must be 3-63 lowercase letters, digits, or hyphens")
		}
		if strings.EqualFold(keyID, bucket) || strings.EqualFold(secret, bucket) {
			return BackupStorageResolved{}, errors.New("Cloudflare R2 Access Key ID and Secret Access Key must be R2 S3 API token credentials, not the bucket name")
		}
		if strings.EqualFold(keyID, acct) || strings.EqualFold(secret, acct) {
			return BackupStorageResolved{}, errors.New("Cloudflare R2 Access Key ID and Secret Access Key must be R2 S3 API token credentials, not the Cloudflare Account ID")
		}
		return BackupStorageResolved{
			BaseURL:         fmt.Sprintf("s3:https://%s.r2.cloudflarestorage.com/%s", acct, bucket),
			AccessKeyID:     keyID,
			SecretAccessKey: secret,
			Region:          "auto",
		}, nil

	case BackupProviderS3Compatible, "s3":
		base := strings.TrimRight(strings.TrimSpace(in.S3BaseURL), "/")
		if !IsValidS3BaseURL(base) {
			return BackupStorageResolved{}, errors.New("S3 Restic base URL must start with s3:https:// and include a bucket path")
		}
		region := strings.TrimSpace(in.Region)
		if region == "" {
			region = "us-east-1"
		}
		if strings.ContainsAny(region, "\r\n\x00") {
			return BackupStorageResolved{}, errors.New("AWS_DEFAULT_REGION contains invalid characters")
		}
		return BackupStorageResolved{
			BaseURL:         base,
			AccessKeyID:     keyID,
			SecretAccessKey: secret,
			Region:          region,
		}, nil

	default:
		return BackupStorageResolved{}, fmt.Errorf("unsupported backup storage provider %q (use %q or %q)", in.Provider, BackupProviderCloudflareR2, BackupProviderS3Compatible)
	}
}
