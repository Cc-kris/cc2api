package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

// 平台请求绑定标签统一从平台清单派生，避免手写 oneof 白名单漂移：
//   - group_platform：具体分组平台及特殊 composite 分组（不含 Ollama）；
//   - concrete_platform：已登记的具体平台（含 Ollama）；
//   - quota_platform：允许设置用户平台额度。
func init() {
	engine, ok := binding.Validator.Engine().(*validator.Validate)
	if !ok {
		return
	}
	_ = engine.RegisterValidation("group_platform", func(fl validator.FieldLevel) bool {
		platform := fl.Field().String()
		return platform == domain.PlatformComposite || domain.IsGroupPlatform(platform)
	})
	_ = engine.RegisterValidation("concrete_platform", func(fl validator.FieldLevel) bool {
		return domain.IsConcretePlatform(fl.Field().String())
	})
	_ = engine.RegisterValidation("quota_platform", func(fl validator.FieldLevel) bool {
		return domain.IsQuotaPlatform(fl.Field().String())
	})
}
