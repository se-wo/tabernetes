// harness.mjs: helpers for the end-to-end tests of the page. The tests run
// with node:test under run.mjs, which starts the page in headless Chromium
// (docs/docker-node-check/browser.mjs). Each helper runs command lines in the
// shell of the tab over one DevTools connection of the test process, the same
// call as `node docs/docker-node-check/tab.mjs run`. See README.md.
//
// Env: CDP_PORT (default 9222), E2E_NODES (default "tab,worker"): the nodes
// that forEachNode gives.
import { execFile } from "node:child_process";
import { randomBytes } from "node:crypto";
import { createRequire } from "node:module";
import path from "node:path";
import { after } from "node:test";
import { fileURLToPath } from "node:url";

// require() also finds a global install through NODE_PATH; import does not.
const require = createRequire(import.meta.url);

// The DevTools connection of this process to the browser of browser.mjs and
// the page with the terminal. One connection for all calls: a new process of
// tab.mjs for each command line costs about half a second.
let browserPromise = null, pagePromise = null;

// tabPage resolves with the Playwright page of the terminal. devtools.mjs
// uses it too.
export function tabPage() {
  if (pagePromise) return pagePromise;
  const { chromium } = require("playwright");
  const b = (browserPromise = chromium.connectOverCDP(`http://127.0.0.1:${process.env.CDP_PORT || "9222"}`));
  const p = (pagePromise = (async () => {
    const browser = await b;
    for (const pg of browser.contexts().flatMap((c) => c.pages())) {
      if (await pg.evaluate(() => !!globalThis.tabernetesTerminal).catch(() => false)) return pg;
    }
    await browser.close();
    throw new Error("no page with a ready terminal; is browser.mjs running?");
  })());
  p.catch(() => {
    if (pagePromise === p) browserPromise = pagePromise = null;
  });
  return p;
}

// The connection must not keep the test process alive. The browser belongs
// to browser.mjs: close only the connection, after the tests. An after hook
// of a test file (one that deletes a namespace) can run a command line later:
// from then on, each command line closes the connection when it is done.
let ended = false;
async function disconnect() {
  const b = browserPromise;
  browserPromise = pagePromise = null;
  if (b) await (await b.catch(() => null))?.close();
}
after(() => {
  ended = true;
  return disconnect();
});

const clean = (s) => s.replace(/\r/g, "").replace(/\x1b\[[0-9;?]*[A-Za-z]/g, "");

// The shell of the tab runs one command line at a time: all calls of this
// process go through one queue.
let queue = Promise.resolve();

// shell runs a command line in the shell of the tab and resolves with
// {out, rc}, as `tab.mjs run`. After timeout seconds it cancels the command
// line (rc 124). It rejects only if it cannot reach the page.
function shell(line, { timeout = 120 } = {}) {
  const exec = async () => {
    const page = await tabPage();
    const call = page.evaluate(async ([src, ms]) => {
      let out = "";
      const t = globalThis.tabernetesTerminal;
      const run = globalThis.tabernetes.shell(src, (s) => (out += s), t.builtins);
      const timer = new Promise((r) => setTimeout(() => r("timeout"), ms));
      const rc = await Promise.race([run, timer]);
      if (rc === "timeout") {
        globalThis.tabernetes.cancel();
        return { out: out + "\n(harness: timed out, cancelled)\n", rc: 124 };
      }
      return { out, rc };
    }, [line, timeout * 1000]);
    // A page that does not answer at all.
    let timer;
    const hang = new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error(`the page did not answer in ${timeout + 60} s: ${line}`)), (timeout + 60) * 1000);
    });
    try {
      const r = await Promise.race([call, hang]);
      // As tab.mjs prints it: a last line ends with a newline.
      const out = clean(r.out);
      return { out: out && !out.endsWith("\n") ? out + "\n" : out, rc: Number(r.rc) || 0 };
    } finally {
      clearTimeout(timer);
      if (ended) await disconnect();
    }
  };
  const p = queue.then(exec, exec);
  queue = p.catch(() => {});
  return p;
}

// tab runs `node tab.mjs <args>` for its other commands (screen, logs,
// status) and resolves with {out, rc}. It rejects only if tab.mjs cannot
// connect to the page. Command lines go through run, without a process.
const tabScript = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../docs/docker-node-check/tab.mjs");
export function tab(args, { timeout = 120 } = {}) {
  if (args[0] === "run") return shell(args[1], { timeout });
  const exec = () => new Promise((resolve, reject) => {
    execFile(process.execPath, [tabScript, ...args], {
      env: { ...process.env, TIMEOUT: String(timeout) },
      maxBuffer: 64 << 20,
      timeout: (timeout + 60) * 1000,
    }, (err, stdout, stderr) => {
      const rc = err ? (typeof err.code === "number" ? err.code : 1) : 0;
      // 2: tab.mjs found no page with a ready terminal.
      if (err && (rc === 2 || err.killed)) reject(new Error(`tab.mjs ${args[0]}: ${stderr || err.message}`));
      else resolve({ out: stdout + stderr, rc });
    });
  });
  const p = queue.then(exec, exec);
  queue = p.catch(() => {});
  return p;
}

// run runs a command line in the shell of the tab: {out, rc}.
export const run = (line, opts) => shell(line, opts);

// sh runs a command line and resolves with its output. It rejects if the
// command line does not exit with 0.
export async function sh(line, opts) {
  const { out, rc } = await run(line, opts);
  if (rc !== 0) throw new Error(`$ ${line}\nexit status ${rc}\n${out}`);
  return out;
}

// kubectl runs kubectl with a string of arguments and resolves with its
// output.
export const kubectl = (args, opts) => sh(`kubectl ${args}`, opts);

// getJSON resolves with the parsed output of `kubectl get <args> -o json`.
export async function getJSON(args, opts) {
  return JSON.parse(await kubectl(`get ${args} -o json`, opts));
}

// apply applies a manifest, in namespace ns if given. The manifest is YAML
// or JSON text, an object or a list of objects.
export function apply(manifest, ns) {
  if (typeof manifest !== "string") {
    manifest = JSON.stringify(Array.isArray(manifest) ? { apiVersion: "v1", kind: "List", items: manifest } : manifest, null, 1);
  }
  if (manifest.includes("\nEOF\n")) throw new Error("apply: the manifest contains a line EOF");
  return kubectl(`apply${ns ? ` -n ${ns}` : ""} -f - <<'EOF'\n${manifest.trimEnd()}\nEOF`);
}

// waitFor calls fn until it resolves with a truthy value and resolves with
// that value. Errors of fn count as "not yet". After timeout seconds it
// rejects with the last value or error and with what describe gives.
export async function waitFor(fn, { timeout = 180, interval = 0.5, what = "the condition" } = {}) {
  const end = Date.now() + timeout * 1000;
  let last;
  for (;;) {
    try {
      const v = await fn();
      if (v) return v;
      last = v;
    } catch (e) {
      last = e;
    }
    if (Date.now() >= end) {
      const why = last instanceof Error ? last.message : JSON.stringify(last);
      throw new Error(`waited ${timeout} s for ${what}; last: ${why}`);
    }
    await new Promise((r) => setTimeout(r, interval * 1000));
  }
}

// pod resolves with the Pod object.
export const pod = (ns, name) => getJSON(`pod -n ${ns} ${name}`);

// waitForPod waits until test(pod) is true and resolves with the pod. The
// default test is "the pod has ended or is Ready".
export async function waitForPod(ns, name, test = podDoneOrReady, { timeout = 180 } = {}) {
  let last = null;
  try {
    return await waitFor(async () => {
      last = await pod(ns, name);
      return test(last) && last;
    }, { timeout, what: `pod ${ns}/${name}` });
  } catch (e) {
    const status = last ? JSON.stringify(last.status) : "(no pod)";
    const events = await kubectl(`get events -n ${ns} --field-selector involvedObject.name=${name}`).catch((x) => x.message);
    throw new Error(`${e.message}\nstatus: ${status}\nevents:\n${events}`);
  }
}

// Tests for waitForPod.
export const podPhase = (...phases) => (p) => phases.includes(p.status?.phase);
export const podReady = (p) => !!p.status?.conditions?.some((c) => c.type === "Ready" && c.status === "True");
export const podDoneOrReady = (p) => podPhase("Succeeded", "Failed")(p) || podReady(p);

// logs resolves with the logs of a container of a pod.
export const logs = (ns, name, container) =>
  kubectl(`logs -n ${ns} ${name}${container ? ` -c ${container}` : ""}`);

// namespace creates a namespace with a random name for the test t and
// deletes it after the test. Pass E2E_KEEP=1 to keep it for a look.
export async function namespace(t, prefix = "e2e") {
  const ns = `${prefix}-${randomBytes(3).toString("hex")}`;
  await kubectl(`create namespace ${ns}`);
  if (!process.env.E2E_KEEP) t.after(() => kubectl(`delete namespace ${ns} --wait=false`).catch(() => {}));
  return ns;
}

// The name of the tab node of the page.
export const TAB_NODE = "tab";

// worker resolves with the name of a node worker (addnode) that is Ready.
// It starts one if the page has none. All tests share it.
let workerName = null;
export async function worker() {
  if (workerName) return workerName;
  const ready = (n) => n.status?.conditions?.some((c) => c.type === "Ready" && c.status === "True");
  const workers = async () => (await getJSON("nodes")).items.filter((n) => n.metadata.name.startsWith("tab-worker-"));
  if (!(await workers()).length) await sh("addnode");
  workerName = await waitFor(async () => (await workers()).find(ready)?.metadata.name,
    { timeout: 300, what: "a Ready node worker" });
  return workerName;
}

// nodeName resolves "tab" or "worker" to the name of the node.
export const nodeName = (kind) => (kind === "worker" ? worker() : Promise.resolve(TAB_NODE));

// NODES are the kinds of nodes that the tests run on: "tab" and "worker"
// (the column "Nodes" of docs/wasi-sockets.md, section 10.3).
export const NODES = (process.env.E2E_NODES || "tab,worker").split(",").map((s) => s.trim()).filter(Boolean);

// forEachNode(kinds, fn) gives fn each kind of kinds that is in NODES.
// Use it to make one test for each node:
//
//   forEachNode(["tab", "worker"], (kind) => test(`... on ${kind}`, ...));
export function forEachNode(kinds, fn) {
  for (const kind of kinds) if (NODES.includes(kind)) fn(kind);
}

// onNode returns the nodeSelector of a pod spec that puts the pod on a node.
export const onNode = (node) => ({ "kubernetes.io/hostname": node });
