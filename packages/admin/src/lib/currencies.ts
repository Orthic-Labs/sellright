/** The currencies the engine prices in (engine/internal/adminsettings/names.go), the usual ones first. The engine has the last word. */
const USUAL = ['USD', 'EUR', 'GBP', 'CAD', 'AUD', 'INR'];
const REST = ('AED ANG ARS AWG AZN BAM BBD BDT BGN BMD BND BOB BRL BSD BWP BYN BZD CHF CNY COP CRC CZK DKK DOP DZD EGP ETB FJD GEL GHS GIP GTQ '
  + 'GYD HKD HNL IDR ILS JMD KES KGS KHR KYD KZT LKR MAD MDL MKD MMK MOP MUR MXN MYR NAD NGN NIO NOK NPR NZD PAB PEN PHP PKR PLN QAR RON RSD SAR '
  + 'SCR SEK SGD THB TRY TTD TZS UAH UYU UZS ZAR ZMW').split(' ');

function named(code: string): string {
  try { return `${code} · ${new Intl.DisplayNames(['en'], { type: 'currency' }).of(code) ?? code}`; } catch { return code; }
}

/** What a list of currencies offers; the saved one is always among them. */
export const currencyChoices = (saved: string) => [...new Set([...USUAL, ...(saved ? [saved] : []), ...REST])].map((code) => ({ code, label: named(code) }));
