import { defineConfig } from 'eslint/config';
import tseslint from 'typescript-eslint';

export default defineConfig({
  files: ['frontend/src/**/*.{ts,tsx}'],
  extends: [tseslint.configs.recommended],
  rules: { complexity: ['error', 15] },
});
