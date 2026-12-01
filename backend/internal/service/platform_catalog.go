package service

import (
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

// PlatformCatalog 是前端使用的平台清单。它被写成前端内置清单
// frontend/src/constants/platformCatalog.builtin.json（见
// TestFrontendBuiltinPlatformCatalogInSync），前端据此生成平台选项与展示名，
// 新登记的平台只需重新生成该文件，无需修改前端代码。
//
// 与上游的差异（V06-T04）：上游的 PlatformCatalogEntry 还有 MultiProtocol
// 字段，用于多协议 API Key 供应商的 provider profile（接入模式、各协议默认
// 基址、内置分流规则）。provider profile 在本版未启用（V11-R01 才做），因此
// 本版不含该字段，JSON 里也不会出现 multi_protocol。
type PlatformCatalog struct {
	Platforms []domain.PlatformSpec `json:"platforms"`
	// CompositePrecedence 是组合分组逐平台回退的顺序（先命中者生效）。
	// 本版 composite 未启用（domain.CompositePrecedencePlatformIDs 不存在），
	// 暂用全部具体平台按展示顺序填充占位；V09 启用 composite 时再切回上游的
	// composite precedence 顺序。
	CompositePrecedence []string `json:"composite_precedence"`
}

// BuildPlatformCatalog 按展示顺序返回全部具体平台（不含 composite）。
func BuildPlatformCatalog() PlatformCatalog {
	specs := domain.Platforms()
	catalog := PlatformCatalog{
		Platforms:           make([]domain.PlatformSpec, 0, len(specs)),
		CompositePrecedence: domain.ConcretePlatformIDs(),
	}
	catalog.Platforms = append(catalog.Platforms, specs...)
	return catalog
}

// MarshalPlatformCatalogJSON 把清单序列化为前端内置清单文件的最终内容：
// 两空格缩进、键顺序由结构体字段决定、结尾换行。生成目标
// （`make generate-platform-catalog`）与同步测试都使用它，保证逐字节一致。
func MarshalPlatformCatalogJSON() ([]byte, error) {
	data, err := json.MarshalIndent(BuildPlatformCatalog(), "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
