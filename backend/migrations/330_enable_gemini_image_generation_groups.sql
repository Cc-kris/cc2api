UPDATE groups
SET allow_image_generation = TRUE
WHERE platform IN ('gemini', 'antigravity')
  AND allow_image_generation = FALSE;
