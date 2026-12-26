import { useId } from 'react';
import type { Kind } from './SiteKind';

/** A drawing of the site someone is about to have: it follows the kind of site, its name and its currency. Its colours
 *  are the drawn site's own, so they do not follow the admin's theme. */
export function SiteScene({ kind, name, currency = 'USD', className = '' }: { kind: Kind; name: string; currency?: string; className?: string }) {
  const title = name.trim() || (kind.portfolio ? 'Your name' : 'Your shop');
  return (
    <svg viewBox="0 0 640 440" preserveAspectRatio="xMidYMin slice" className={`block w-full ${className}`} aria-hidden="true" focusable="false">
      <rect width="640" height="440" fill="#fff" />
      {kind.portfolio ? <Portfolio title={title} selling={kind.selling} currency={currency} /> : <Shop title={title} currency={currency} />}
    </svg>
  );
}

const cut = (s: string, n: number) => ([...s].length > n ? `${[...s].slice(0, n - 1).join('').trimEnd()}…` : s);

function price(amount: number, currency: string) {
  try { return new Intl.NumberFormat(undefined, { style: 'currency', currency, maximumFractionDigits: 0 }).format(amount); } catch { return String(amount); }
}

function Bag({ x, y, color }: { x: number; y: number; color: string }) {
  return <g transform={`translate(${x} ${y})`} fill="none" stroke={color} strokeWidth="1.8" strokeLinejoin="round"><path d="M1 6h14l1 12H0z" /><path d="M4.5 8V5a3.5 3.5 0 0 1 7 0v3" /></g>;
}

function Head({ title, links, color, bag }: { title: string; links: string[]; color: string; bag: boolean }) {
  return (
    <g fill={color}>
      <text x="28" y="36" fontSize="17" fontWeight="700">{cut(title, 26)}</text>
      {links.map((l, i) => <text key={l} x={(bag ? 566 : 612) - (links.length - 1 - i) * 74} y="35" fontSize="12.5" textAnchor="end" opacity="0.85">{l}</text>)}
      {bag && <Bag x={594} y={20} color={color} />}
    </g>
  );
}

const PRODUCTS = [
  { name: 'Desk tray', amount: 32, back: '#efdcd6', draw: <><path d="M44 74h52v18H44z" fill="#8d7f78" /><path d="M34 88h72v24H34z" fill="#3b3431" /></> },
  { name: 'Tote', amount: 24, back: '#f0e3d1', draw: <><path d="M56 72c0-26 28-26 28 0" fill="none" stroke="#3b3431" strokeWidth="3" /><path d="M46 70h48l9 50H37z" fill="#3b3431" /></> },
  { name: 'Cup', amount: 22, back: '#dbe5ea', draw: <><path d="M86 74h8a13 13 0 0 1 0 26h-6" fill="none" stroke="#3b3431" strokeWidth="4" /><path d="M46 62h42l-5 56H51z" fill="#3b3431" /></> },
  { name: 'Notebook', amount: 18, back: '#ece6d3', draw: <><rect x="46" y="52" width="50" height="68" rx="3" fill="#3b3431" /><path d="M54 52v68" stroke="#6d615b" strokeWidth="2" /><path d="M64 70h22M64 80h16" stroke="#a5978f" strokeWidth="2" /></> },
];

function Shop({ title, currency }: { title: string; currency: string }) {
  return (
    <>
      <Head title={title} links={['Shop', 'Journal', 'Contact']} color="#1f1a17" bag />
      <rect y="58" width="640" height="142" fill="#d9674a" />
      <path d="M424 200a96 96 0 0 1 192 0z" fill="#e58a6c" />
      <g transform="translate(446 62) scale(1.12)">{PRODUCTS[2].draw}</g>
      <text x="28" y="124" fontSize={title.length > 18 ? 24 : 32} fontWeight="700" fill="#fff">{cut(title, 28)}</text>
      <rect x="28" y="146" width="92" height="30" rx="4" fill="#fff" />
      <text x="74" y="165.5" fontSize="12.5" fontWeight="600" textAnchor="middle" fill="#1f1a17">Shop all</text>
      {PRODUCTS.map((p, i) => (
        <g key={p.name} transform={`translate(${28 + i * 149} 220)`}>
          <rect width="137" height="160" rx="4" fill={p.back} />
          {p.draw}
          <text y="180" fontSize="13" fill="#1f1a17">{p.name}</text>
          <text y="199" fontSize="13" fontWeight="600" fill="#1f1a17">{price(p.amount, currency)}</text>
        </g>
      ))}
    </>
  );
}

type Light = { sky: [string, string]; sun: string; hills: [string, string, string]; sunAt: [number, number] };
const DUSK: Light = { sky: ['#4a4a7d', '#f0a184'], sun: '#ffe9c4', hills: ['#a8706a', '#6b4a5c', '#2a2238'], sunAt: [186, 86] };
const PLACES: Array<Light & { name: string; amount: number }> = [
  { name: 'Dunes', amount: 65, sky: ['#e9a45c', '#fbe3b4'], sun: '#fff4d6', hills: ['#d08d55', '#b0673c', '#7c3f26'], sunAt: [300, 80] },
  { name: 'Coast', amount: 65, sky: ['#2f6f8f', '#bfe0dc'], sun: '#f7fbef', hills: ['#5f9da6', '#2f6c80', '#143f55'], sunAt: [110, 70] },
  { name: 'Night', amount: 75, sky: ['#0c1030', '#38407c'], sun: '#e9ecff', hills: ['#2a3166', '#181d47', '#090b20'], sunAt: [280, 60] },
  { name: 'Forest', amount: 70, sky: ['#7fa58d', '#e6edcf'], sun: '#fffbe6', hills: ['#6f9a7c', '#3f6d55', '#1d3d31'], sunAt: [200, 74] },
];

function Hills({ light, x, y, width, height }: { light: Light; x: number; y: number; width: number; height: number }) {
  const id = useId();
  return (
    <svg x={x} y={y} width={width} height={height} viewBox="0 0 400 240" preserveAspectRatio="xMidYMid slice">
      <linearGradient id={id} x1="0" y1="0" x2="0" y2="1"><stop offset="0" stopColor={light.sky[0]} /><stop offset="0.7" stopColor={light.sky[1]} /></linearGradient>
      <rect width="400" height="240" fill={`url(#${id})`} />
      <circle cx={light.sunAt[0]} cy={light.sunAt[1]} r="20" fill={light.sun} />
      <path d="M0 140C40 120 66 96 104 104S160 138 196 122 262 84 300 100 360 132 400 112V240H0z" fill={light.hills[0]} />
      <path d="M0 172C50 146 92 150 132 164S214 182 256 156 344 142 400 164V240H0z" fill={light.hills[1]} />
      <path d="M0 196C60 208 104 184 160 194S282 220 400 190V240H0z" fill={light.hills[2]} />
    </svg>
  );
}

function Portfolio({ title, selling, currency }: { title: string; selling: boolean; currency: string }) {
  const tall = selling ? 88 : 132;
  return (
    <>
      <Hills light={DUSK} x={0} y={0} width={640} height={300} />
      <Head title={title} links={selling ? ['Prints', 'Galleries', 'Contact'] : ['Galleries', 'Journal', 'Contact']} color="#fff" bag={selling} />
      <text x="28" y="272" fontSize={title.length > 18 ? 28 : 40} fontWeight="700" fill="#fff">{cut(title, 28)}</text>
      {PLACES.map((p, i) => (
        <g key={p.name}>
          <Hills light={p} x={4 + i * 159} y={304} width={155} height={tall} />
          {selling && <>
            <text x={10 + i * 159} y={412} fontSize="12.5" fill="#1f1a17">{p.name}, print</text>
            <text x={10 + i * 159} y={430} fontSize="12.5" fontWeight="600" fill="#1f1a17">{price(p.amount, currency)}</text>
          </>}
        </g>
      ))}
    </>
  );
}
