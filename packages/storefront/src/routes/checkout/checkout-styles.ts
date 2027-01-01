import { MESSAGING_HOMES } from '~/components/checkout/payment-messaging';

const WAIT_STYLES = MESSAGING_HOMES.map((cc) => `html[data-sr-cc]:not([data-sr-cc="${cc}"]) [data-wait-for="${cc}"]{display:none!important}`).join('\n');

export const CHECKOUT_STYLES = `
.checkout-layout{min-height:100vh;background:linear-gradient(to right,#2c2926 42%,var(--color-parchment) 42%)}
.checkout-columns{align-items:stretch}
/* DP-5: the shell's summary paint hosts (platform/early-paint.ts) are empty and hidden until the parse-time script paints them; a painted host hides the Qwik skeleton beside it. */
[data-sr-host]:not([data-painted]){display:none}
[data-sr-host][data-painted]+[data-sr-skel]{display:none}
/* The painted total is as tall as the loaded one (#836). */
[data-sr-host="total"]{line-height:1}
/* #836: the page says which country's shoppers the pay-later line's place is kept for (data-wait-for); the parse-time script says where this one is. */
${WAIT_STYLES}
.checkout-left,.checkout-right{min-height:100%}
/* Desktop: centre the summary inside the dark 42% panel instead of hugging the seam (columns sit in a max-w-7xl container with px-8 and a gap; left col ~ 42% of the space left after the gap). */
@media (min-width:1024px){
  .checkout-columns{--co-gap:2rem;--co-left:calc(max(0px,(100vw - 80rem)/2) + 2rem)}
  .checkout-left{position:relative;left:calc(-1 * max(0px,(2 * var(--co-left) + 0.42 * (min(100vw,80rem) - 4rem - var(--co-gap)) - 42vw) / 2))}
}
@media (min-width:1280px){.checkout-columns{--co-gap:3rem}}
.checkout-cta{display:block;width:100%;background:#141210;color:#FDFAF6;opacity:1;cursor:pointer;height:50px;font-size:11px;letter-spacing:0.14em;text-transform:uppercase;border-radius:3px;border:none;font-weight:500;transition:opacity 0.2s;position:relative}
.checkout-cta:hover{opacity:0.88}
.checkout-cta-label{transition:color 0.18s ease}
.checkout-cta-stop-icon{position:absolute;right:20px;top:50%;transform:translateY(-50%);display:inline-flex;align-items:center;justify-content:center;opacity:1;pointer-events:none;transition:opacity 0.18s ease;color:#A8A29E}
.checkout-cta-inline{position:relative}
.checkout-cta-tooltip{position:absolute;left:50%;top:calc(100% + 8px);transform:translateX(-50%) translateY(-4px);opacity:0;pointer-events:none;background:rgba(250,248,244,0.98);color:rgba(28,25,23,0.76);border:1px solid rgba(176,168,152,0.48);box-shadow:0 8px 20px rgba(28,25,23,0.12);font-size:11px;line-height:1;padding:7px 10px;border-radius:4px;white-space:nowrap;transition:all 0.18s ease;z-index:5}
.checkout-cta-tooltip::before{content:'';position:absolute;left:50%;top:-4px;transform:translateX(-50%) rotate(45deg);width:8px;height:8px;background:rgba(250,248,244,0.98);border-left:1px solid rgba(176,168,152,0.48);border-top:1px solid rgba(176,168,152,0.48)}
.checkout-cta-inline.checkout-cta-inline-invalid:hover .checkout-cta-tooltip{opacity:1;transform:translateX(-50%) translateY(0)}
.checkout-right input::placeholder,
.checkout-right select::placeholder,
.checkout-right textarea::placeholder {
  color: rgba(100, 85, 65, 0.42) !important;
}
.payment-placeholder{
  padding:2px 0;
  text-align:center;
  font-size:11px;
  color:rgba(100,85,65,0.4);
  letter-spacing:0.02em;
  line-height:1.6;
}
.sticky-cta-bar{
  display:none;
}
/* Stacked columns (below lg, where .checkout-columns is not flex): no 42% desktop band; the summary is its own dark card (#339). */
@media (max-width:1023px){
  .checkout-layout{background:var(--color-parchment)}
  .checkout-left{background:#2c2926}
  .checkout-right{background:transparent}
}
@media (max-width:767px){
  /* #404: payment-to-footer gap ~24px (14px section margin + 10px); the sticky bar's clearance sits after the footer instead. */
  .checkout-right-inner{padding-bottom:10px!important}
  .checkout-right{margin-bottom:0!important}
  .checkout-container{padding-bottom:0!important}
  body:has(.sticky-cta-bar){padding-bottom:calc(72px + env(safe-area-inset-bottom))}
  .checkout-cta-inline{display:none}
  .checkout-below-cta{display:none}
  .sticky-cta-bar{
    display:flex;
    position:fixed;
    bottom:0;left:0;right:0;
    z-index:40;
    background:var(--color-parchment);
    border-top:1px solid rgba(var(--color-accent-rgb),0.18);
    padding:12px 16px calc(12px + env(safe-area-inset-bottom));
    align-items:center;
    gap:12px;
    box-shadow:0 -4px 20px rgba(0,0,0,0.06);
    visibility:visible;
    transition:transform 0.2s ease,visibility 0s linear 0s;
  }
  /* #532: while the express pay buttons are on screen the bar steps aside (CheckoutMobileCta), as .sr-mobile-bar does. */
  .sticky-cta-bar.is-yielding{transform:translateY(110%);visibility:hidden;pointer-events:none;transition:transform 0.2s ease,visibility 0s linear 0.2s}
  /* CLS: the total arrives with the live read (a dash, then the formatted total); a fixed-width column keeps PLACE ORDER (flex:1) from
     narrowing and moving when it does. */
  .sticky-cta-total{
    flex:0 0 auto;
    min-width:96px;
    text-align:left;
  }
  .sticky-cta-total-amount{white-space:nowrap}
  .sticky-cta-total-label{
    font-size:10px;
    letter-spacing:0.1em;
    text-transform:uppercase;
    color:rgba(100,85,65,0.5);
    line-height:1;
    margin-bottom:3px;
  }
  .sticky-cta-total-amount{
    font-size:16px;
    font-weight:500;
    color:#141210;
    line-height:1;
  }
  .sticky-cta-btn{
    flex:1;
    background:#141210;
    color:#FDFAF6;
    border:none;
    height:46px;
    border-radius:3px;
    font-size:11px;
    letter-spacing:0.14em;
    text-transform:uppercase;
    font-weight:500;
    cursor:pointer;
    transition:opacity 0.2s;
    opacity:1;
  }
  .sticky-cta-btn:active{opacity:0.85;}
  .sticky-cta-btn[aria-disabled="true"]{cursor:not-allowed;}
}
` as const;
