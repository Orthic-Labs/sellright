/** Shared by storekit*.vec.ts: a throwaway certificate authority shaped like Apple's, kept in STOREKIT_CA so that every
 *  corpus trusts the same root, and a signer. The keys never leave that directory. */
import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { createPrivateKey, sign, X509Certificate } from 'node:crypto';
import { Environment, SignedDataVerifier } from '@apple/app-store-server-library';

const dir = process.env.STOREKIT_CA!, LEAF = '1.2.840.113635.100.6.11.1=critical,ASN1:NULL\n', MIDDLE = '1.2.840.113635.100.6.2.1=critical,ASN1:NULL\n';
const run = (...args: string[]) => execFileSync('openssl', args, { cwd: dir, stdio: 'pipe' });
function root(name: string) { run('ecparam', '-name', 'prime256v1', '-genkey', '-noout', '-out', name + '.key'); run('req', '-x509', '-new', '-key', name + '.key', '-days', '20000', '-subj', '/CN=Synthetic Root ' + name + '/', '-addext', 'basicConstraints=critical,CA:true', '-out', name + '.pem'); }
function cert(name: string, issuer: string, subject: string, ext: string, curve = 'prime256v1') {
  run('ecparam', '-name', curve, '-genkey', '-noout', '-out', name + '.key'); run('req', '-new', '-key', name + '.key', '-subj', subject, '-out', name + '.csr'); writeFileSync(`${dir}/${name}.ext`, ext);
  run('x509', '-req', '-in', name + '.csr', '-CA', issuer + '.pem', '-CAkey', issuer + '.key', '-CAcreateserial', '-days', '20000', '-sha256', '-extfile', name + '.ext', '-out', name + '.pem');
}
if (!existsSync(dir + '/done')) {
  mkdirSync(dir, { recursive: true }); root('root'); root('stranger');
  const ca = 'basicConstraints=critical,CA:true\n', no = 'basicConstraints=critical,CA:false\n', ocsp = 'authorityInfoAccess=OCSP;URI:http://127.0.0.1:47999/', mid = '/CN=Synthetic Middle/', leaf = '/CN=Synthetic Leaf/';
  cert('middle', 'root', mid, ca + MIDDLE + ocsp + 'middle\n'); cert('leaf', 'middle', leaf, no + LEAF + ocsp + 'leaf\n'); cert('leaf-plain', 'middle', leaf, no); cert('leaf-384', 'middle', leaf, no + LEAF, 'secp384r1'); cert('leaf-gone', 'middle', leaf, no + LEAF + ocsp + 'gone\n'); cert('leaf-silent', 'middle', leaf, no + LEAF + ocsp + 'silent\n');
  cert('middle-plain', 'root', mid, ca); cert('leaf-b', 'middle-plain', leaf, no + LEAF); cert('middle-end', 'root', mid, no + MIDDLE); cert('leaf-c', 'middle-end', leaf, no + LEAF); cert('middle-x', 'stranger', mid, ca + MIDDLE); cert('leaf-x', 'middle-x', leaf, no + LEAF);
  const may = no + 'extendedKeyUsage=OCSPSigning\n'; for (const by of ['root', 'middle']) { cert('says-' + by, by, '/CN=Synthetic Responder/', may); cert('mute-' + by, by, '/CN=Synthetic Clerk/', no); }
  cert('says-stranger', 'stranger', '/CN=Synthetic Responder/', may);
  writeFileSync(dir + '/done', '');
}
const der = (name: string) => new X509Certificate(readFileSync(`${dir}/${name}.pem`)).raw;
export const rootDer = der('root');
export const CHAINS = { good: ['leaf', 'middle', 'root'], 'unmarked leaf': ['leaf-plain', 'middle', 'root'], 'unmarked middle': ['leaf-b', 'middle-plain', 'root'], 'middle is no authority': ['leaf-c', 'middle-end', 'root'], stranger: ['leaf-x', 'middle-x', 'stranger'], 'stranger with our root': ['leaf-x', 'middle-x', 'root'],
  'wrong middle': ['leaf-b', 'middle', 'root'], 'other curve': ['leaf-384', 'middle', 'root'], revoked: ['leaf-gone', 'middle', 'root'], silent: ['leaf-silent', 'middle', 'root'] } as const;
const b64 = (b: Buffer | string) => Buffer.from(b).toString('base64url');
export function jws(payload: unknown, o: { chain?: keyof typeof CHAINS; header?: object; raw?: string } = {}) {
  const chain = CHAINS[o.chain ?? 'good'], head = b64(JSON.stringify({ alg: 'ES256', x5c: chain.map((c) => der(c).toString('base64')), ...o.header })), body = b64(o.raw ?? JSON.stringify(payload));
  return `${head}.${body}.${b64(sign('sha256', Buffer.from(`${head}.${body}`), { key: createPrivateKey(readFileSync(`${dir}/${chain[0]}.key`)), dsaEncoding: 'ieee-p1363' }))}`;
}
export const verifiers = (bundle: string, appleId: number | undefined, online = false) => ({ sandbox: new SignedDataVerifier([rootDer], online, Environment.SANDBOX, bundle), ...(appleId === undefined ? {} : { production: new SignedDataVerifier([rootDer], online, Environment.PRODUCTION, bundle, appleId) }) });
/** An OCSP answer good for fifty years, signed by a responder the issuer certified, or by another signer. */
export function answer(request: Buffer, issuer: string, status: 'V' | 'R', serialOf: string, signer = 'says-' + issuer) {
  const serial = new X509Certificate(readFileSync(`${dir}/${serialOf}.pem`)).serialNumber;
  writeFileSync(dir + '/ask.der', request); writeFileSync(dir + '/index.txt', `${status}\t800101000000Z\t${status === 'R' ? '260101000000Z' : ''}\t${serial.length % 2 ? '0' + serial : serial}\tunknown\t/CN=x\n`);
  run('ocsp', '-index', 'index.txt', '-CA', issuer + '.pem', '-rsigner', signer + '.pem', '-rkey', signer + '.key', '-reqin', 'ask.der', '-respout', 'answer.der', '-ndays', '18000', '-rmd', 'sha256', '-no_nonce');
  return readFileSync(dir + '/answer.der');
}
