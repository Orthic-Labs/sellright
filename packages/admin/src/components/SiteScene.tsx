import { useId } from 'react';
import chair from '../assets/site/chair.webp';
import cliffs from '../assets/site/cliffs.webp';
import coast from '../assets/site/coast.webp';
import cup from '../assets/site/cup.webp';
import dunes from '../assets/site/dunes.webp';
import mountains from '../assets/site/mountains.webp';
import notebook from '../assets/site/notebook.webp';
import planter from '../assets/site/planter.webp';
import road from '../assets/site/road.webp';
import room from '../assets/site/room.webp';
import type { Kind } from './SiteKind';

/** An example of the site someone is about to have: it follows the kind of site, its name and its currency. Its colours are the
 *  site's own, so they do not follow the admin's theme. Where its photographs come from: assets/site/README.md. */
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
  { name: 'Chair', amount: 140, photo: chair }, { name: 'Cup', amount: 22, photo: cup }, { name: 'Planter', amount: 34, photo: planter }, { name: 'Notebook', amount: 18, photo: notebook },
];

/** A photograph with rounded corners, or none for r = 0. */
function Photo({ src, x = 0, y = 0, width, height, r = 0 }: { src: string; x?: number; y?: number; width: number; height: number; r?: number }) {
  return <image href={src} x={x} y={y} width={width} height={height} preserveAspectRatio="xMidYMid slice" style={r ? { clipPath: `inset(0 round ${r}px)` } : undefined} />;
}

/** Keeps white words readable on a photograph. */
function Shade({ y = 0, width, height, from, to }: { y?: number; width: number; height: number; from: string; to: 'right' | 'top' }) {
  const id = useId();
  return (
    <>
      <linearGradient id={id} x1="0" y1={to === 'top' ? 1 : 0} x2={to === 'right' ? 1 : 0} y2="0"><stop offset="0" stopColor={from} /><stop offset="1" stopColor={from} stopOpacity="0" /></linearGradient>
      <rect y={y} width={width} height={height} fill={`url(#${id})`} />
    </>
  );
}

function Shop({ title, currency }: { title: string; currency: string }) {
  return (
    <>
      <Head title={title} links={['Shop', 'Journal', 'Contact']} color="#1f1a17" bag />
      <Photo src={room} y={58} width={640} height={142} />
      <Shade y={58} width={420} height={142} from="rgb(31 22 17 / 0.82)" to="right" />
      <text x="28" y="124" fontSize={title.length > 18 ? 24 : 32} fontWeight="700" fill="#fff">{cut(title, 28)}</text>
      <rect x="28" y="146" width="92" height="30" rx="4" fill="#fff" />
      <text x="74" y="165.5" fontSize="12.5" fontWeight="600" textAnchor="middle" fill="#1f1a17">Shop all</text>
      {PRODUCTS.map((p, i) => (
        <g key={p.name} transform={`translate(${28 + i * 149} 220)`}>
          <Photo src={p.photo} width={137} height={160} r={4} />
          <text y="180" fontSize="13" fill="#1f1a17">{p.name}</text>
          <text y="199" fontSize="13" fontWeight="600" fill="#1f1a17">{price(p.amount, currency)}</text>
        </g>
      ))}
    </>
  );
}

const PLACES = [{ name: 'Dunes', amount: 65, photo: dunes }, { name: 'Coast', amount: 65, photo: coast }, { name: 'Cliffs', amount: 75, photo: cliffs }, { name: 'Road', amount: 70, photo: road }];

function Portfolio({ title, selling, currency }: { title: string; selling: boolean; currency: string }) {
  const tall = selling ? 88 : 132;
  return (
    <>
      <Photo src={mountains} width={640} height={300} />
      <Shade width={640} height={300} from="rgb(12 10 24 / 0.6)" to="top" />
      <Head title={title} links={selling ? ['Prints', 'Galleries', 'Contact'] : ['Galleries', 'Journal', 'Contact']} color="#fff" bag={selling} />
      <text x="28" y="272" fontSize={title.length > 18 ? 28 : 40} fontWeight="700" fill="#fff">{cut(title, 28)}</text>
      {PLACES.map((p, i) => (
        <g key={p.name}>
          <Photo src={p.photo} x={4 + i * 159} y={304} width={155} height={tall} />
          {selling && <>
            <text x={10 + i * 159} y={412} fontSize="12.5" fill="#1f1a17">{p.name}, print</text>
            <text x={10 + i * 159} y={430} fontSize="12.5" fontWeight="600" fill="#1f1a17">{price(p.amount, currency)}</text>
          </>}
        </g>
      ))}
    </>
  );
}
