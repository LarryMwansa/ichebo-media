package config

import (
	"strings"
	"testing"
)

func clearMediaEnv(t *testing.T) {
	vars := []string{
		"MEDIA_S3_ENDPOINT", "MEDIA_S3_REGION", "MEDIA_S3_ACCESS_KEY", "MEDIA_S3_SECRET_KEY",
		"MEDIA_UPLOAD_BUCKET", "MEDIA_DELIVERY_BUCKET", "MEDIA_CDN_BASE_URL",
		"MEDIA_DJANGO_WEBHOOK_URL", "MEDIA_DJANGO_API_KEY",
		"MEDIA_FFMPEG_PATH", "MEDIA_DJANGO_CALLBACK_PATH", "MEDIA_CORS_ALLOWED_ORIGIN",
	}
	for _, v := range vars {
		t.Setenv(v, "")
	}
}

func TestValidate_LocalMode_OnlyRequiresWebhookVars(t *testing.T) {
	clearMediaEnv(t)
	t.Setenv("MEDIA_DJANGO_WEBHOOK_URL", "https://app.example.com")
	t.Setenv("MEDIA_DJANGO_API_KEY", "secret")

	cfg := Load()
	if !cfg.LocalMode {
		t.Fatal("expected LocalMode when MEDIA_S3_ENDPOINT is empty")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected no error in local mode with webhook vars set, got: %v", err)
	}
}

func TestValidate_MissingWebhookVars_Fails(t *testing.T) {
	clearMediaEnv(t)

	cfg := Load()
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error when webhook vars are missing")
	}
}

func TestValidate_S3EndpointSetButOtherS3VarsMissing_Fails(t *testing.T) {
	clearMediaEnv(t)
	t.Setenv("MEDIA_S3_ENDPOINT", "https://s3.example.com")
	t.Setenv("MEDIA_DJANGO_WEBHOOK_URL", "https://app.example.com")
	t.Setenv("MEDIA_DJANGO_API_KEY", "secret")

	cfg := Load()
	if cfg.LocalMode {
		t.Fatal("expected non-local mode when MEDIA_S3_ENDPOINT is set")
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error when S3 endpoint is set but other S3 vars are missing")
	}
}

func TestValidate_FullProductionConfig_Passes(t *testing.T) {
	clearMediaEnv(t)
	t.Setenv("MEDIA_S3_ENDPOINT", "https://s3.example.com")
	t.Setenv("MEDIA_S3_REGION", "eu-central")
	t.Setenv("MEDIA_S3_ACCESS_KEY", "key")
	t.Setenv("MEDIA_S3_SECRET_KEY", "secret")
	t.Setenv("MEDIA_UPLOAD_BUCKET", "ics-media-upload")
	t.Setenv("MEDIA_DELIVERY_BUCKET", "ics-media-delivery")
	t.Setenv("MEDIA_CDN_BASE_URL", "https://cdn.example.com")
	t.Setenv("MEDIA_DJANGO_WEBHOOK_URL", "https://app.example.com")
	t.Setenv("MEDIA_DJANGO_API_KEY", "secret")
	// "true" always exits 0 regardless of args — stands in for ffmpeg so this
	// test does not depend on ffmpeg actually being installed on the host.
	t.Setenv("MEDIA_FFMPEG_PATH", "true")

	cfg := Load()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected no error with full production config, got: %v", err)
	}
}

func TestValidate_NonLocalMode_MissingFFmpeg_Fails(t *testing.T) {
	clearMediaEnv(t)
	t.Setenv("MEDIA_S3_ENDPOINT", "https://s3.example.com")
	t.Setenv("MEDIA_S3_REGION", "eu-central")
	t.Setenv("MEDIA_S3_ACCESS_KEY", "key")
	t.Setenv("MEDIA_S3_SECRET_KEY", "secret")
	t.Setenv("MEDIA_UPLOAD_BUCKET", "ics-media-upload")
	t.Setenv("MEDIA_DELIVERY_BUCKET", "ics-media-delivery")
	t.Setenv("MEDIA_CDN_BASE_URL", "https://cdn.example.com")
	t.Setenv("MEDIA_DJANGO_WEBHOOK_URL", "https://app.example.com")
	t.Setenv("MEDIA_DJANGO_API_KEY", "secret")
	t.Setenv("MEDIA_FFMPEG_PATH", "/no/such/ffmpeg-binary")

	cfg := Load()
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error when ffmpeg is missing outside local mode")
	}
}

func TestValidate_LocalMode_MissingFFmpeg_StillPasses(t *testing.T) {
	clearMediaEnv(t)
	t.Setenv("MEDIA_DJANGO_WEBHOOK_URL", "https://app.example.com")
	t.Setenv("MEDIA_DJANGO_API_KEY", "secret")
	t.Setenv("MEDIA_FFMPEG_PATH", "/no/such/ffmpeg-binary")

	cfg := Load()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("local mode must not require ffmpeg at startup, got: %v", err)
	}
}

func TestLoad_CallbackPathDefault(t *testing.T) {
	clearMediaEnv(t)
	cfg := Load()
	if cfg.DjangoCallbackPath != "/media/callbacks/transcode/" {
		t.Fatalf("unexpected default callback path: %q", cfg.DjangoCallbackPath)
	}
}

func TestLoad_CallbackPathOverride(t *testing.T) {
	clearMediaEnv(t)
	t.Setenv("MEDIA_DJANGO_CALLBACK_PATH", "/custom/path/")
	cfg := Load()
	if cfg.DjangoCallbackPath != "/custom/path/" {
		t.Fatalf("expected override to take effect, got: %q", cfg.DjangoCallbackPath)
	}
}

func TestLoad_CORSDefaultNoLongerStale(t *testing.T) {
	clearMediaEnv(t)
	cfg := Load()
	if strings.Contains(cfg.CORSAllowedOrigin, "app.ichebo.org") || strings.Contains(cfg.CORSAllowedOrigin, "sceptre.ichebo.org") {
		t.Fatalf("default CORS origin still references the old prototype hostnames: %q", cfg.CORSAllowedOrigin)
	}
}
