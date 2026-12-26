// 与后端 DefaultAllowImageGenerationForPlatform 保持一致（上游 47cb84b8b）：
// 这些平台新建分组默认允许生图，创建请求里传 false 也不会关闭。
const imageGenerationDefaultPlatforms = new Set(["antigravity", "gemini", "grok"]);

export const defaultAllowImageGenerationForPlatform = (platform: string): boolean =>
  imageGenerationDefaultPlatforms.has(platform);