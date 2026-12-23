// The storefront has its own rules (packages/storefront/eslint.config.js); this covers the scripts of the other folders.
export default [
  {
    ignores: [
      '**/node_modules/**',
      '**/dist/**',
      '**/.audit/**',
      '**/.agent/**',
      '**/.cache/**',
      '.right-release/**',
      '**/src/generated/**',
      '**/*.config.*',
      'packages/**',
    ],
  },
];
