/* Sets the chosen look before the first paint. A file of its own: the admin's security policy refuses scripts inside the page. Kept by src/lib/look.ts. */
(function () {
  var r = document.documentElement;
  try {
    var get = function (k) { return localStorage.getItem(k); };
    var t = get('sr-theme'), m = get('sr-mode') || 'system', side = get('sr-sidebar') || (t ? 'dark' : 'match');
    var dark = m === 'dark' || (m === 'system' && window.matchMedia('(prefers-color-scheme: dark)').matches);
    r.dataset.theme = t || 'neutral';
    r.dataset.sidebar = side;
    if (dark) r.classList.add('dark');
    var vars = JSON.parse(get('sr-accent-vars') || 'null');
    if (vars) [vars[dark ? 'dark' : 'light'], side === 'dark' ? vars.shell : null].forEach(function (set) { for (var k in set || {}) r.style.setProperty(k, set[k]); });
  } catch (e) { r.dataset.sidebar = r.dataset.sidebar || 'match'; }
})();
