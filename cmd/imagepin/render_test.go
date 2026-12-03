package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadValues(t *testing.T) {
	gitops := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(gitops, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("values/app/base.yaml", "image:\n  repository: ghcr.io/org/app\n  tag: \"1.0\"\nkeep: base\n")
	write("values/app/override.yaml", "image:\n  tag: \"2.0\"\n")
	write("values/app/overlays/a.yaml", "extra: a\n")

	tests := []struct {
		name      string
		files     []string
		want      map[string]any
		wantFiles []string
		wantErr   string
	}{
		{
			name:  "later files win, nested keys merge",
			files: []string{"$values/values/app/base.yaml", "$values/values/app/override.yaml"},
			want: map[string]any{
				"image": map[string]any{"repository": "ghcr.io/org/app", "tag": "2.0"},
				"keep":  "base",
			},
			wantFiles: []string{manifestPrefix + "values/app/base.yaml", manifestPrefix + "values/app/override.yaml"},
		},
		{
			name:      "glob that matches nothing is not an error",
			files:     []string{"$values/values/app/base.yaml", "$values/values/none/*.yaml"},
			want:      map[string]any{"image": map[string]any{"repository": "ghcr.io/org/app", "tag": "1.0"}, "keep": "base"},
			wantFiles: []string{manifestPrefix + "values/app/base.yaml"},
		},
		{
			name:      "glob that matches is merged",
			files:     []string{"$values/values/app/overlays/*.yaml"},
			want:      map[string]any{"extra": "a"},
			wantFiles: []string{manifestPrefix + "values/app/overlays/a.yaml"},
		},
		{
			name:    "missing literal file is an error",
			files:   []string{"$values/values/app/missing.yaml"},
			wantErr: "missing values file",
		},
		{
			name:    "source other than $values is an error",
			files:   []string{"values.yaml"},
			wantErr: "unhandled values source",
		},
		{
			name:    "path escaping the render is an error",
			files:   []string{"$values/../outside.yaml"},
			wantErr: "escapes the render directory",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, files, err := loadValues(gitops, tt.files)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("values = %v, want %v", got, tt.want)
			}
			var sources []string
			for _, f := range files {
				sources = append(sources, f.source)
			}
			if !reflect.DeepEqual(sources, tt.wantFiles) {
				t.Errorf("files = %v, want %v", sources, tt.wantFiles)
			}
		})
	}
}
