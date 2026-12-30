import js from '@eslint/js';
import tsPlugin from '@typescript-eslint/eslint-plugin';
import tsParser from '@typescript-eslint/parser';
import qwikPlugin from 'eslint-plugin-qwik';
import globals from 'globals';

// HTML that is written as text runs as code. It is allowed in the files below, which make it themselves or clean it first
// (utils/sanitize.ts); a new place has to be looked at and added here.
const RAW_HTML = "Raw HTML: use RichContent with toSanitizedHtml, or have the file reviewed and listed in eslint.config.js.";
const RAW_HTML_FILES = [
  'src/entry.ssr.tsx',
  'src/components/head/head.tsx',
  'src/platform/deferred-loader.server.ts',
  'src/platform/head.tsx',
  'src/platform/inline-stylesheet.server.ts',
  'src/platform/license/turnstile.ts',
  'src/platform/widgets/RichContent.tsx',
  'src/routes/blog/\\[slug\\]/index.tsx',
  'src/routes/products/\\[...slug\\]/ProductPageView.tsx',
];

export default [
  // Global ignores (replaces .eslintignore)
  {
    ignores: [
      '**/*.log',
      '**/.DS_Store',
      '.vscode/settings.json',
      '.history',
      '.yarn',
      'bazel-*',
      'bazel-bin',
      'bazel-out',
      'bazel-qwik',
      'bazel-testlogs',
      'dist',
      'dist-dev',
      // Built server bundles and the e2e build (git-ignored)
      'server',
      'dist-e2e',
      'server-e2e',
      // Type declarations of a package a brand ships as published: no code runs from them, and they are not ours to restyle
      'src/brand/**/vendor/**/*.d.ts',
      // Sample trees the checkers and tools read as data; several break the rules on purpose
      'scripts/fixtures/brand-lint/tree',
      'scripts/fixtures/layers/snippets',
      'scripts/fixtures/layers/tree',
      'tools/compose/fixtures/base-fixture',
      'tools/compose/fixtures/brand-fixture',
      'tools/inventory/fixtures',
      'lib',
      'etc',
      'external',
      'node_modules',
      'temp',
      'tsc-out',
      'tsdoc-metadata.json',
      'target',
      'output',
      'rollup.config.js',
      'build',
      'maintenance-server.js',
      'public/**/*.js',
      'scripts/**/*.js',
      'tailwind.config.mjs',
      '.cache',
      '.vscode',
      '.rollup.cache',
      'tsconfig.tsbuildinfo',
      'vite.config.ts',
      'src/generated'
    ]
  },

  // Base JavaScript recommended rules
  js.configs.recommended,
  
  // Node scripts and tools; some pass functions that run in a browser page
  {
    files: ['**/*.mjs'],
    languageOptions: { globals: { ...globals.browser, ...globals.node } },
  },

  // Configuration for TypeScript and Qwik files
  {
    files: ['**/*.{ts,tsx,js,jsx}'],
    languageOptions: {
      parser: tsParser,
      parserOptions: {
        project: ['./tsconfig.check.json'],
        tsconfigRootDir: import.meta.dirname,
        ecmaVersion: 2021,
        sourceType: 'module',
        ecmaFeatures: {
          jsx: true,
        },
      },
      globals: {
        ...globals.browser,
        ...globals.node,
        ...globals.es2021,
        // Additional globals
        NodeJS: 'readonly',
      },
    },
    plugins: {
      '@typescript-eslint': tsPlugin,
      'qwik': qwikPlugin,
    },
    rules: {
      // Extend TypeScript recommended rules
      ...tsPlugin.configs.recommended.rules,
      // Extend Qwik recommended rules  
      ...qwikPlugin.configs.recommended.rules,
      
      // Your custom rules (migrated from .eslintrc.cjs)
      '@typescript-eslint/no-explicit-any': 'off',
      '@typescript-eslint/explicit-module-boundary-types': 'off',
      '@typescript-eslint/no-inferrable-types': 'off',
      '@typescript-eslint/no-non-null-assertion': 'off',
      '@typescript-eslint/no-empty-object-type': 'off', // Updated from deprecated no-empty-interface
      '@typescript-eslint/no-namespace': 'off',
      '@typescript-eslint/no-empty-function': 'off',
      '@typescript-eslint/no-this-alias': 'off',
      '@typescript-eslint/ban-types': 'off',
      '@typescript-eslint/ban-ts-comment': 'off',
      'prefer-spread': 'off',
      'no-case-declarations': 'off',
      'no-console': 'off',
      '@typescript-eslint/no-unused-vars': ['error', { 
        'argsIgnorePattern': '^_',
        'varsIgnorePattern': '^_',
        'caughtErrorsIgnorePattern': '^_'
      }],
      '@typescript-eslint/no-unused-expressions': ['error', { 
        'allowTaggedTemplates': true,
        'allowShortCircuit': true,
        'allowTernary': true 
      }],
      'qwik/no-use-visible-task': 'off',
      'qwik/loader-location': 'off',
    },
  },

  {
    files: ['src/**/*.{ts,tsx}'],
    ignores: ['**/*.test.{ts,tsx}', ...RAW_HTML_FILES],
    rules: {
      'no-restricted-syntax': ['error',
        { selector: "JSXAttribute[name.name='dangerouslySetInnerHTML']", message: RAW_HTML },
        { selector: "Property[key.name='dangerouslySetInnerHTML']", message: RAW_HTML },
        { selector: "AssignmentExpression[left.property.name=/^(innerHTML|outerHTML)$/]", message: RAW_HTML },
        { selector: "CallExpression[callee.property.name=/^(insertAdjacentHTML|createContextualFragment|setHTMLUnsafe)$/]", message: RAW_HTML },
        { selector: "CallExpression[callee.object.name='document'][callee.property.name=/^write(ln)?$/]", message: RAW_HTML },
      ],
    },
  },
];
