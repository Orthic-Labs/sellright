(() => {
  const style=document.createElement('style');style.textContent='body{padding-top:44px!important}.demo-toolbar{position:fixed;inset:0 0 auto;z-index:10000;height:44px;background:#173f34;color:white;display:flex;align-items:center;gap:12px;padding:0 16px;font:13px/1.2 system-ui}.demo-toolbar a{color:white;white-space:nowrap}.demo-toolbar nav{display:flex;gap:4px;margin-right:auto}.demo-toolbar nav a{display:flex;align-items:center;height:32px;padding:0 10px;border-radius:4px;text-decoration:none}.demo-toolbar nav a:hover{background:#ffffff26}.demo-toolbar nav a[aria-current]{background:white;color:#173f34;font-weight:600}.demo-toolbar button{background:transparent;color:white;border:1px solid #ffffff80;border-radius:4px;height:32px;padding:0 10px;cursor:pointer;white-space:nowrap}@media(max-width:600px){.demo-toolbar{font-size:12px;padding:0 8px;gap:6px}.demo-toolbar nav a,.demo-toolbar button{padding:0 7px}}';document.head.append(style);
  const bar=document.createElement('div');bar.className='demo-toolbar';
  // The same three choices as the shop's bar (DemoBar.tsx). They are plain links: the demo's server answers them with the visitor's other store.
  const sites=document.createElement('nav');sites.setAttribute('aria-label','Demo');
  for(const [key,label] of [['shop','Shop'],['portfolio','Portfolio'],['prints','Portfolio + prints']]){const a=document.createElement('a');a.href='/admin?site='+key;a.textContent=label;a.dataset.site=key;sites.append(a);}
  const shop=document.createElement('a');shop.href='/';shop.textContent='Site';
  const reset=document.createElement('button');reset.textContent='Reset';reset.title='Start again with a new sample site';
  let home='/';
  const show=site=>{home=site==='shop'?'/shop':'/';shop.href=home;sites.querySelectorAll('a').forEach(a=>{if(a.dataset.site===site)a.setAttribute('aria-current','true');});};
  const session=()=>fetch('/demo/session').then(r=>r.ok?r.json():null).then(s=>{if(s)show(s.site);return !!s;}).catch(()=>false);
  // Nobody is signed in yet on a first visit; the bar learns the site after the sign-in.
  session().then(known=>{if(known)return;const wait=setInterval(()=>{if(document.cookie.includes('sr_csrf='))session().then(ok=>{if(ok)clearInterval(wait);});},1000);});
  reset.onclick=async()=>{if(!confirm('Reset this sample site?'))return;const csrf=document.cookie.split('; ').find(v=>v.startsWith('sr_csrf='))?.slice(8);const r=await fetch('/demo/reset',{method:'POST',headers:{'content-type':'application/json','x-csrf-token':csrf??''},body:'{}'});if(r.ok){localStorage.removeItem('sellright-demo-cart');location.assign(home);}else alert('Could not reset the demo. Please retry.');};
  bar.append(sites,shop,reset);document.body.append(bar);
  style.textContent+='[aria-live].fixed.top-3{top:56px!important}';
  // The admin SPA is mounted at /admin on the demo (BrowserRouter basename), so
  // compare app paths with that prefix stripped.
  const appPath=(pathname)=>pathname.replace(/^\/admin(?=\/|$)/,'')||'/';
  const allowed=['/','/orders','/products','/inventory','/customers','/reports','/activity','/collections','/discounts','/loyalty','/reviews','/blog','/waitlist','/settings/seo'];
  function trimNavigation(){
    document.querySelectorAll('aside a').forEach(a=>{const path=appPath(new URL(a.href).pathname);if(!allowed.includes(path))a.style.display='none';});
    document.querySelectorAll('input[type=file]').forEach(input=>{input.disabled=true;const label=input.closest('label');if(label){label.title='File uploads are disabled in the public demo';label.style.opacity='.45';label.style.pointerEvents='none';}});
    document.querySelectorAll('button').forEach(b=>{if(['Add group','Add pictures','Set as featured','Remove from gallery'].includes(b.textContent.trim())||['Set as featured','Remove from gallery'].includes(b.title)||/^(Import|Upload)\b/.test(b.textContent.trim())){b.disabled=true;b.title='External files and option editing are unavailable in this demo';}});
  }
  function injectLoginHint(){
    if(!appPath(location.pathname).startsWith('/login'))return;
    const form=document.querySelector('form');
    if(!form)return;
    // The real Login page's email field is type="email" + required, so the
    // browser's own constraint validation blocks submitting the bare literal
    // "admin" (no @) before it ever reaches our fetch. Relaxing it to a plain
    // text field is a client-side demo affordance only — the server-side
    // credential check in the demo engine is what actually authorizes
    // anything, and it accepts the same literal either way.
    const emailInput=form.querySelector('input[type=email]');
    if(emailInput)emailInput.type='text';
    if(form.querySelector('.demo-login-hint'))return;
    const hint=document.createElement('p');
    hint.className='demo-login-hint';
    hint.style.cssText='margin:0 0 14px;font:12px system-ui;color:#173f34;background:#e9f3ee;border:1px solid #173f3440;border-radius:6px;padding:8px 10px;text-align:center';
    hint.textContent='Demo login: admin / admin';
    form.prepend(hint);
  }
  const root=document.getElementById('root');
  if(root)new MutationObserver(()=>{trimNavigation();injectLoginHint();}).observe(root,{subtree:true,childList:true});
  trimNavigation();injectLoginHint();
})();
