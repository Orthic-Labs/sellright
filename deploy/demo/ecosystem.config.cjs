const path = require('node:path');
const root = path.resolve(__dirname, '../..');
const state = path.join(process.env.HOME, '.local/state/sellright-demo');

module.exports = {
  apps: [
    { name: 'sellright-demo-db', script: './postgres.mjs', cwd: __dirname,
      interpreter: 'node', kill_timeout: 10000, restart_delay: 3000 },
    // DEMO_BIND_HOST is the production bind: nginx runs in Docker and reaches the host over the bridge gateway 172.22.0.1
    // (127.0.0.1 would 502); the firewall keeps the port off the public interface. Use 127.0.0.1 without that bridge.
    { name: 'sellright-demo', script: path.join(root, 'engine/bin/sellright-engine'), args: 'demo', cwd: __dirname,
      interpreter: 'none', kill_timeout: 10000, restart_delay: 3000,
      env: { NODE_ENV: 'production', DEMO_ROOT: root, DEMO_RUNTIME_CONFIG: path.join(state, 'runtime.json'), DEMO_BIND_HOST: '172.22.0.1' } },
    // The generic storefront, which the demo passes /shop to. It has no database and no secrets.
    { name: 'sellright-demo-storefront', script: './run-storefront.mjs', cwd: __dirname,
      interpreter: 'node', kill_timeout: 10000, restart_delay: 3000,
      max_memory_restart: '256M' },
  ],
};
