// The practice mode (k8s/tabernetes/task.go, docs/practice-tasks.md): every
// task of `task list` sets up, fails its check in the start state, and
// passes it after its own solution. The checks must not depend on
// /root/.kube/config, and `task check` must pass once right after the
// solution: it waits for the cluster to settle by itself.
import { test } from "node:test";
import assert from "node:assert/strict";
import { run, sh } from "./harness.mjs";

// The tasks run on the tab node only (their namespaces have no node
// selector, so a page with node workers would spread the pods).
const ids = async () => {
  const out = await sh("task list --reset");
  return [...out.matchAll(/^ {2}[ ✓] ([a-z0-9-]+) /gm)].map((m) => m[1]);
};

test("task list shows 9 tasks and the feedback link", async () => {
  const list = await ids();
  assert.equal(list.length, 9, list.join(" "));
  assert.match(await sh("task help"), /issues\/new\?template=practice-feedback\.md/);
});

test("every task: start, check fails, solution, check passes", async (t) => {
  // Checks run as the admin, whatever the context of /root/.kube/config.
  await sh("cp /root/.kube/config /root/.kube/config.task-e2e");
  await sh("kubectl config set-context --current --namespace=kube-system");
  t.after(() => sh("mv /root/.kube/config.task-e2e /root/.kube/config").catch(() => {}));

  for (const id of await ids()) {
    await t.test(id, async () => {
      const started = Date.now();
      let r = await run(`task start ${id}`, { timeout: 180 });
      assert.equal(r.rc, 0, r.out);
      assert.match(r.out, new RegExp(`Namespace: task-`));
      const setup = (Date.now() - started) / 1000;

      // The start state does not pass by itself. For config-rbac this
      // runs auth can-i with a "no" (#128): the tab must stay alive.
      r = await run("task check", { timeout: 120 });
      assert.equal(r.rc, 1, r.out);
      assert.match(r.out, /✗/);

      // The solution, as one command line: its here-documents need that.
      const solution = (await sh(`task solution ${id}`)).replace(/^-- spoiler.*\n/, "");
      r = await run(solution, { timeout: 180 });
      assert.equal(r.rc, 0, `solution of ${id}:\n${r.out}`);

      // Once, without waitFor: task check waits for the cluster itself.
      r = await run("task check", { timeout: 120 });
      assert.equal(r.rc, 0, `task check after the solution of ${id}:\n${r.out}`);
      assert.match(r.out, /All \d+ checks pass/);
      t.diagnostic(`${id}: setup ${setup.toFixed(1)} s, total ${((Date.now() - started) / 1000).toFixed(1)} s`);

      r = await run(`task reset ${id}`, { timeout: 180 });
      assert.equal(r.rc, 0, r.out);
    });
  }
  assert.match(await sh("task list"), /9 of 9 done/);
});

test("task start leaves a namespace without the task label alone", async (t) => {
  await sh("kubectl create namespace task-rollout");
  t.after(() => sh("kubectl delete namespace task-rollout --wait=false").catch(() => {}));
  const r = await run("task start deploy-rollout", { timeout: 60 });
  assert.equal(r.rc, 1, r.out);
  assert.match(r.out, /left alone/);
  assert.equal((await run("kubectl get namespace task-rollout")).rc, 0);
});
