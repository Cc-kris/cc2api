package service

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

const frontendBuiltinPlatformCatalogPath = "../../../frontend/src/constants/platformCatalog.builtin.json"

// TestFrontendBuiltinPlatformCatalogInSync 保证后端平台清单与前端内置清单
// 逐字节一致。后端清单变化后必须运行 `make generate-platform-catalog`
// 重新生成 frontend/src/constants/platformCatalog.builtin.json。
func TestFrontendBuiltinPlatformCatalogInSync(t *testing.T) {
	expected, err := MarshalPlatformCatalogJSON()
	if err != nil {
		t.Fatalf("MarshalPlatformCatalogJSON: %v", err)
	}
	got, err := os.ReadFile(frontendBuiltinPlatformCatalogPath)
	if err != nil {
		t.Fatalf("read builtin catalog (run `make generate-platform-catalog`): %v", err)
	}
	if !bytes.Equal(got, expected) {
		t.Errorf("frontend builtin platform catalog is out of sync with BuildPlatformCatalog();\nrun `make generate-platform-catalog` to regenerate %s", frontendBuiltinPlatformCatalogPath)
	}
}

// TestGenerateFrontendBuiltinPlatformCatalog 是 `make generate-platform-catalog`
// 的执行入口：设置 GENERATE_PLATFORM_CATALOG=1 时把当前清单写入前端内置清单
// 文件，否则跳过。普通 `go test` 不会改写工作区文件。
func TestGenerateFrontendBuiltinPlatformCatalog(t *testing.T) {
	if os.Getenv("GENERATE_PLATFORM_CATALOG") == "" {
		t.Skip("set GENERATE_PLATFORM_CATALOG=1 to regenerate the frontend builtin catalog")
	}
	data, err := MarshalPlatformCatalogJSON()
	if err != nil {
		t.Fatalf("MarshalPlatformCatalogJSON: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(frontendBuiltinPlatformCatalogPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(frontendBuiltinPlatformCatalogPath, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", frontendBuiltinPlatformCatalogPath, err)
	}
	t.Logf("wrote %s (%d bytes)", frontendBuiltinPlatformCatalogPath, len(data))
}

func TestBuildPlatformCatalogMatchesDomain(t *testing.T) {
	catalog := BuildPlatformCatalog()
	specs := domain.Platforms()
	if len(catalog.Platforms) != len(specs) {
		t.Fatalf("platform count = %d, want %d", len(catalog.Platforms), len(specs))
	}
	for i, spec := range specs {
		if catalog.Platforms[i] != spec {
			t.Errorf("platforms[%d] = %+v, want %+v", i, catalog.Platforms[i], spec)
		}
	}
	wantIDs := domain.ConcretePlatformIDs()
	if len(catalog.CompositePrecedence) != len(wantIDs) {
		t.Fatalf("composite_precedence len = %d, want %d (V06 placeholder = concrete IDs)", len(catalog.CompositePrecedence), len(wantIDs))
	}
	for i, id := range wantIDs {
		if catalog.CompositePrecedence[i] != id {
			t.Errorf("composite_precedence[%d] = %q, want %q", i, catalog.CompositePrecedence[i], id)
		}
	}
}
