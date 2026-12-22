// The Go image keeps the commands of the TypeScript image (deploy/compose.yaml, sellright.sh), so that the image alone
// chooses the engine. This file is installed under each of those names and replaces Node with the engine: same process id,
// environment, streams, signals and exit code.
'use strict';
const { basename } = require('node:path');

const commands = {
  'migrate.js': 'migrate', 'bootstrap.js': 'bootstrap', 'setup-link.js': 'setup-link', 'seed-admin.js': 'seed-admin',
  'agent-token.js': 'agent-token', 'maintenance-cli.js': 'maintenance', 'gen-signing-key.js': 'gen-signing-key',
  'totp-secrets.js': 'totp-secrets', 'functional-check.js': 'functional-check',
  // The server: the scheduler runs in this process when JOBS_ENABLED=1, as in the TypeScript engine.
  'index.js': process.env.JOBS_ENABLED === '1' ? 'worker' : 'serve',
};
const command = commands[basename(__filename)];
if (!command) throw new Error(`no engine command for ${__filename}`);
const binary = '/usr/local/bin/sellright-engine';
process.removeAllListeners('warning'); // process.execve is marked experimental
process.execve(binary, [binary, command, ...process.argv.slice(2)], process.env);
