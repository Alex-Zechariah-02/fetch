// k6 load run of a Fetch mix at a constant arrival rate (open model): through
// the gateway (gateway), straight to each API with the caller's token
// (local, for built-in protection), or straight to each API with the
// identity headers a gateway would add (direct, nothing checked). Tokens come
// from the file demo tokens wrote before the run, so sign-in is never timed.
// Requests are spread evenly: the n-th request of a scenario takes the n-th
// class of a cycle that interleaves the classes by share, and the n-th
// customer of a seeded shuffle of the accounts, so no account's rate depends
// on chance. Start the Fetch host with demo up -role fetch -measure (with
// -local or -standalone for those modes).
//
// Environment: MODE gateway|local|direct, MIX (mix file, default mix.json),
// RATE (requests/s), WARMUP and DURATION (k6 durations), or STEPS
// (comma-separated rates of a capacity ramp after the warm-up at the first
// one) with STEP (each step's duration); GATEWAY (https origin), FETCH_IP,
// CERT and KEY (the gateway's client certificate), TOKENS (demo tokens file),
// CUSTOMERS (1 to 9,999; 999 gives the accounts of runs before 10,000 were
// seeded), SEED.
import http from 'k6/http';
import exec from 'k6/execution';
import { SharedArray } from 'k6/data';
import { Counter, Rate } from 'k6/metrics';

const env = (name, fallback) => __ENV[name] || fallback;
const mix = JSON.parse(open(env('MIX', './mix.json')));
const mode = env('MODE', 'gateway');
const rate = Number(env('RATE', '500'));
const customers = Number(env('CUSTOMERS', '9999'));
const fetchIP = env('FETCH_IP', '127.0.0.3');
const gateway = env('GATEWAY', 'https://localhost:9480');
const seed = Number(env('SEED', '20261111'));
// One copy of the token file for every virtual user (k6 SharedArray): parsed
// per user, 10,000 tokens (about 7 MB) would cost gigabytes at high rates.
const tokenFile = env('TOKENS', './tokens.json');
const tokens = mode === 'direct' ? null : {
  customers: new SharedArray('customers', () => JSON.parse(open(tokenFile)).customers),
  ...new SharedArray('others', () => {
    const file = JSON.parse(open(tokenFile));
    return [{ merchants: file.merchants, limited: file.limited, expires: file.expires }];
  })[0],
};
// The service ports and account names of the direct and local modes; cmd/demo's
// tests compare the file with the services and the token file.
const stack = JSON.parse(open('./stack.json'));
const expected = new Rate('expected');
const answers = new Counter('answers');
// Statuses counted one by one; anything else is counted as other.
const statuses = ['0', '200', '201', '400', '401', '403', '404', '409', '429', '500', '502', '503', '504'];

if (!['gateway', 'local', 'direct'].includes(mode)) {
  throw new Error(`MODE ${mode}: gateway, local or direct`);
}

// One scenario for the whole run, so the warm-up's connections carry into the
// measured windows; each request is tagged with its window by the time it
// starts: warmup, then measured, or step-<rate> in a ramp. Durations are in
// seconds (k6 durations ending in s).
const seconds = (text) => Number(text.replace(/s$/, ''));
const steps = env('STEPS', '').split(',').filter(Boolean).map(Number);
const warmup = seconds(env('WARMUP', '30s'));
const step = seconds(env('STEP', '40s'));
const top = steps.length > 0 ? Math.max(...steps) : rate;
const vus = { preAllocatedVUs: Math.max(50, top / 5), maxVUs: Math.max(200, top), exec: 'request' };
let windows;
let scenarios;
if (steps.length > 0) {
  windows = steps.map((s, i) => ({ name: `step-${s}`, from: warmup + i * step }));
  const stages = [{ duration: `${warmup}s`, target: steps[0] }];
  for (const s of steps) {
    stages.push({ duration: '1s', target: s }, { duration: `${step - 1}s`, target: s });
  }
  scenarios = { run: { executor: 'ramping-arrival-rate', startRate: steps[0], timeUnit: '1s', stages, ...vus } };
} else {
  windows = [{ name: 'measured', from: warmup }];
  const duration = `${warmup + seconds(env('DURATION', '120s'))}s`;
  scenarios = { run: { executor: 'constant-arrival-rate', rate, timeUnit: '1s', duration, ...vus } };
}
function windowAt(elapsed) {
  let name = 'warmup';
  for (const w of windows) {
    if (elapsed >= w.from) {
      name = w.name;
    }
  }
  return name;
}

// Every series the summary must show is named by a threshold that always passes.
const thresholds = { dropped_iterations: ['count>=0'] };
for (const { name } of windows) {
  const own = `window:${name}`;
  for (const kind of mix.kinds) {
    thresholds[`http_req_duration{class:${kind.class},${own}}`] = ['max>=0'];
    thresholds[`expected{class:${kind.class},${own}}`] = ['rate>=0'];
  }
  for (const status of [...statuses, 'other']) {
    thresholds[`answers{status:${status},${own}}`] = ['count>=0'];
  }
  thresholds[`http_req_duration{${own}}`] = ['max>=0'];
  thresholds[`http_req_tls_handshaking{${own}}`] = ['max>=0'];
  thresholds[`http_req_connecting{${own}}`] = ['max>=0'];
  thresholds[`http_reqs{proto:HTTP/1.1,${own}}`] = ['count>=0'];
  thresholds[`http_reqs{proto:HTTP/2.0,${own}}`] = ['count>=0'];
  thresholds[`expected{${own}}`] = ['rate>=0'];
  thresholds[`http_reqs{${own}}`] = ['count>=0'];
}

export const options = {
  scenarios,
  thresholds,
  insecureSkipTLSVerify: true,
  tlsAuth: [{ domains: [fetchIP], cert: open(env('CERT', '/certs/client.pem')), key: open(env('KEY', '/certs/client-key.pem')) }],
  discardResponseBodies: true,
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'avg', 'min', 'max', 'count'],
};

// mulberry32 from seed: the same numbers in every VU and every run.
function stream(start) {
  let state = start >>> 0 || 1;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// A token file with fewer customers (one minted before 10,000 were seeded)
// would send requests without a token, read as refusals: stop instead.
if (tokens && tokens.customers.length < customers) {
  throw new Error(`token file holds ${tokens.customers.length} customers, CUSTOMERS is ${customers}`);
}
// A token that expires before the run ends is refused mid-run, and the
// refusals would be counted as results: stop instead. setup checks it once,
// as the run starts: k6 also runs this file for each virtual user it adds
// mid-run, where the whole run would be counted again from that moment.
// k6 --no-setup skips setup, so each request stops the run without its mark.
const runSeconds = steps.length > 0 ? warmup + steps.length * step : warmup + seconds(env('DURATION', '120s'));
export function setup() {
  if (tokens && !(Date.parse(tokens.expires) > Date.now() + runSeconds * 1000)) {
    throw new Error(`the first token expires at ${tokens.expires}, before the ${runSeconds} s run ends`);
  }
  return { expiryChecked: true };
}
// The customers in a seeded shuffle (Fisher-Yates).
const order = Array.from({ length: customers }, (_, i) => i);
const shuffle = stream(seed);
for (let i = order.length - 1; i > 0; i--) {
  const j = Math.floor(shuffle() * (i + 1));
  [order[i], order[j]] = [order[j], order[i]];
}

// The class cycle: smooth weighted round-robin over the shares (in quarters),
// so each class recurs at even intervals instead of in runs.
const weights = mix.kinds.map((kind) => Math.round(kind.share * 4));
const cycle = [];
const credit = weights.map(() => 0);
const total = weights.reduce((sum, w) => sum + w, 0);
for (let n = 0; n < total; n++) {
  let best = 0;
  weights.forEach((w, i) => {
    credit[i] += w;
    if (credit[i] > credit[best]) {
      best = i;
    }
  });
  credit[best] -= total;
  cycle.push(mix.kinds[best]);
}

const { prefix, digits, limited } = stack.customer;
const load = (n) => prefix + String(n).padStart(digits, '0');
const merchantIDs = Object.keys(mix.merchant_items || {});
function caller(as, n) {
  const customer = order[n % customers];
  const merchant = Math.floor(n / cycle.length) % Math.max(1, merchantIDs.length);
  if (mode === 'direct') {
    switch (as) {
      // Customer i is load-(i+1), skipping the limited account, as in the token file.
      case 'customer': return { id: load(customer + 1 < limited ? customer + 1 : customer + 2), roles: 'CUSTOMER' };
      case 'merchant': return { id: stack.merchants[merchantIDs[merchant]], roles: 'MERCHANT', merchant: merchantIDs[merchant] };
      case 'limited': return { id: load(limited), roles: 'CUSTOMER' };
      default: return null;
    }
  }
  switch (as) {
    case 'customer': return tokens.customers[customer];
    case 'merchant': return tokens.merchants.find((m) => m.merchant === merchantIDs[merchant]);
    case 'limited': return tokens.limited;
    default: return null;
  }
}

function origin(path) {
  if (mode === 'gateway') {
    return gateway;
  }
  return `https://${fetchIP}:${stack.ports[path.split('/')[1]]}`;
}

// The start of the run in every checkout key: a second run against the same
// services with the same seed would otherwise repeat the keys, and Orders would
// answer from its saved replies instead of placing an order.
const run = () => Math.floor(exec.scenario.startTime).toString(36);
export function request(data) {
  if (tokens && !(data && data.expiryChecked)) {
    exec.test.abort('setup did not check the token expiry: run without --no-setup');
  }
  const n = exec.scenario.iterationInTest;
  const kind = cycle[n % cycle.length];
  const who = caller(kind.as, n);
  let path = kind.path;
  if (kind.as === 'merchant') {
    path = path.replace('{item}', mix.merchant_items[who.merchant]);
  }
  const headers = {};
  if (who && mode === 'direct') {
    headers['X-Gateway-Subject'] = who.id;
    headers['X-Gateway-Roles'] = who.roles;
  } else if (who) {
    headers.Authorization = `Bearer ${who.token}`;
  }
  let body = null;
  if (kind.body) {
    body = JSON.stringify(mix.bodies[kind.body]);
    headers['Content-Type'] = 'application/json';
    // Fetch admits keys of 16 to 64 letters, digits, underscores or hyphens.
    headers['Idempotency-Key'] = `load-${run()}-${String(__VU).padStart(5, '0')}-${String(__ITER).padStart(9, '0')}`;
  }
  const window = windowAt((Date.now() - exec.scenario.startTime) / 1000);
  const tags = { class: kind.class, expect: String(kind.expect), window };
  const response = http.request(kind.method, origin(path) + path, body, { headers, tags });
  expected.add(response.status === kind.expect, tags);
  const status = String(response.status);
  answers.add(1, { ...tags, status: statuses.includes(status) ? status : 'other' });
}
