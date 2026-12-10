import tseslint from 'typescript-eslint';

export default [
  {
    files: ['frontend/src/**/*.{ts,tsx}'],
    languageOptions: { parser: tseslint.parser },
    rules: { complexity: ['error', 15] },
  },
];
