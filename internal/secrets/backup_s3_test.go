package secrets

import (
	"strings"
	"testing"
)

func TestResolveBackupStorageCloudflareR2(t *testing.T) {
	got, err := ResolveBackupStorage(BackupStorageInput{
		Provider:        BackupProviderCloudflareR2,
		R2AccountID:     "0123456789ABCDEF0123456789ABCDEF",
		R2Bucket:        "aitown-backups",
		AccessKeyID:     "r2-access-key",
		SecretAccessKey: "r2-secret-key",
	})
	if err != nil {
		t.Fatalf("ResolveBackupStorage R2 failed: %v", err)
	}
	if got.BaseURL != "s3:https://0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com/aitown-backups" {
		t.Fatalf("unexpected R2 BaseURL: %q", got.BaseURL)
	}
	if got.Region != "auto" {
		t.Fatalf("expected R2 region=auto, got %q", got.Region)
	}
	if got.AccessKeyID != "r2-access-key" || got.SecretAccessKey != "r2-secret-key" {
		t.Fatalf("unexpected credentials: %+v", got)
	}
}

func TestResolveBackupStorageS3Compatible(t *testing.T) {
	got, err := ResolveBackupStorage(BackupStorageInput{
		Provider:        BackupProviderS3Compatible,
		S3BaseURL:       "s3:https://s3.us-west-004.backblazeb2.com/my-bucket/",
		AccessKeyID:     "b2-key",
		SecretAccessKey: "b2-secret",
	})
	if err != nil {
		t.Fatalf("ResolveBackupStorage S3 failed: %v", err)
	}
	if got.BaseURL != "s3:https://s3.us-west-004.backblazeb2.com/my-bucket" {
		t.Fatalf("unexpected trimmed BaseURL: %q", got.BaseURL)
	}
	if got.Region != "us-east-1" {
		t.Fatalf("expected default region us-east-1, got %q", got.Region)
	}
}

func TestResolveBackupStorageRejectsInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		in   BackupStorageInput
	}{
		{
			name: "bad account id",
			in: BackupStorageInput{
				Provider:        BackupProviderCloudflareR2,
				R2AccountID:     "not-hex!",
				R2Bucket:        "aitown-backups",
				AccessKeyID:     "k",
				SecretAccessKey: "s",
			},
		},
		{
			name: "bad bucket name",
			in: BackupStorageInput{
				Provider:        BackupProviderCloudflareR2,
				R2AccountID:     "0123456789abcdef0123456789abcdef",
				R2Bucket:        "Bad_Bucket",
				AccessKeyID:     "k",
				SecretAccessKey: "s",
			},
		},
		{
			name: "s3 missing bucket path",
			in: BackupStorageInput{
				Provider:        BackupProviderS3Compatible,
				S3BaseURL:       "s3:https://s3.amazonaws.com",
				AccessKeyID:     "k",
				SecretAccessKey: "s",
			},
		},
		{
			name: "s3 non-https",
			in: BackupStorageInput{
				Provider:        BackupProviderS3Compatible,
				S3BaseURL:       "s3:http://minio.local/bucket",
				AccessKeyID:     "k",
				SecretAccessKey: "s",
			},
		},
		{
			name: "placeholder secret",
			in: BackupStorageInput{
				Provider:        BackupProviderCloudflareR2,
				R2AccountID:     "0123456789abcdef0123456789abcdef",
				R2Bucket:        "aitown-backups",
				AccessKeyID:     "replace-key",
				SecretAccessKey: "s",
			},
		},
		{
			name: "identical access key and secret",
			in: BackupStorageInput{
				Provider:        BackupProviderCloudflareR2,
				R2AccountID:     "0123456789abcdef0123456789abcdef",
				R2Bucket:        "aitown-backups",
				AccessKeyID:     "same-value",
				SecretAccessKey: "same-value",
			},
		},
		{
			name: "r2 key matches bucket name",
			in: BackupStorageInput{
				Provider:        BackupProviderCloudflareR2,
				R2AccountID:     "0123456789abcdef0123456789abcdef",
				R2Bucket:        "aitown-backups",
				AccessKeyID:     "aitown-backups",
				SecretAccessKey: "r2-secret-key",
			},
		},
		{
			name: "r2 key matches account id",
			in: BackupStorageInput{
				Provider:        BackupProviderCloudflareR2,
				R2AccountID:     "0123456789abcdef0123456789abcdef",
				R2Bucket:        "aitown-backups",
				AccessKeyID:     "r2-access-key",
				SecretAccessKey: strings.ToUpper("0123456789abcdef0123456789abcdef"),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveBackupStorage(tc.in); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			} else if strings.TrimSpace(err.Error()) == "" {
				t.Fatal("expected non-empty error message")
			}
		})
	}
}
