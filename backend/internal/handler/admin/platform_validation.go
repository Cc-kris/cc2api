package admin

import (
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

type platformValidationRegistrar interface {
	RegisterValidation(tag string, fn validator.Func, callValidationEvenIfNull ...bool) error
}

// 平台请求绑定标签统一从平台清单派生，避免手写 oneof 白名单漂移：
//   - group_platform：具体分组平台及特殊 composite 分组（不含 Ollama）；
//   - concrete_platform：已登记的具体平台（含 Ollama）；
//   - quota_platform：允许设置用户平台额度。
func init() {
	registerPlatformValidations(binding.Validator.Engine())
}

// registerPlatformValidations 将动态平台校验标签注册到校验引擎；
// 引擎类型不匹配或任一标签注册失败必须立即 panic，禁止静默放行未支持平台。
func registerPlatformValidations(engine any) {
	registrar, ok := engine.(platformValidationRegistrar)
	if !ok || registrar == nil {
		panic("platform validation requires a go-playground validator engine")
	}
	if err := registrar.RegisterValidation("group_platform", func(fl validator.FieldLevel) bool {
		platform := fl.Field().String()
		return platform == domain.PlatformComposite || domain.IsGroupPlatform(platform)
	}); err != nil {
		panic(fmt.Errorf("register group_platform validation: %w", err))
	}
	if err := registrar.RegisterValidation("concrete_platform", func(fl validator.FieldLevel) bool {
		return domain.IsConcretePlatform(fl.Field().String())
	}); err != nil {
		panic(fmt.Errorf("register concrete_platform validation: %w", err))
	}
	if err := registrar.RegisterValidation("quota_platform", func(fl validator.FieldLevel) bool {
		return domain.IsQuotaPlatform(fl.Field().String())
	}); err != nil {
		panic(fmt.Errorf("register quota_platform validation: %w", err))
	}
}
