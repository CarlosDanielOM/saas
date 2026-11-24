"""Opt-in real Docker smoke test. Builds/runs/removes only disposable fixture resources.

Uses the already-present dimadb image as a Node base. Does not deploy any service.
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import saas_ops as mod


class FixtureOps(mod.Ops):
    def baseline(self, target):
        # Deliberately no production target: the fixture cannot authorize deployment.
        config = {"services": {"dimadb": {"image": "fixture-only"}}}
        return {"Id": "fixture-only", "Image": "sha256:" + "0" * 64}, config, "fixture", "fixture"

    def readiness(self, container, target, **kwargs):
        inspected = self.inspect("container", container)
        assert not inspected["HostConfig"].get("Binds"), "Candidate has host/production mounts"
        assert not inspected["HostConfig"].get("PortBindings"), "Candidate published a port"
        network = inspected["HostConfig"]["NetworkMode"]
        assert network == "none" or network.startswith("saas-ops-"), "Candidate joined a production network"
        return super().readiness(container, target, **kwargs)


# Fixtures from the host user (uid 1000 when agents run as dev) must be writable by the candidate's own user,
# with no added capabilities. Run against a root image and against an image whose USER is not uid 1000.
WRITES_FIXTURES = """import assert from 'node:assert/strict';
import fs from 'node:fs';
const dir = '/tmp/saas-fixtures';
assert.equal(fs.readFileSync(dir + '/nested/seed.json', 'utf8'), '{}');
for (const name of ['', '/nested', '/nested/seed.json']) {
  const { uid, gid } = fs.statSync(dir + name);
  assert.deepEqual([uid, gid], [process.getuid(), process.getgid()], 'owned by the candidate user and group');
}
fs.appendFileSync(dir + '/calls.jsonl', JSON.stringify({ call: 1 }) + '\\n');
fs.writeFileSync(dir + '/nested/seed.json', '{"changed":true}');
fs.mkdirSync(dir + '/runtime/logs', { recursive: true });
fs.unlinkSync(dir + '/nested/seed.json');
console.log('Fixtures writable by uid ' + process.getuid() + ' gid ' + process.getgid());
"""


def production_ids(ops):
    ids = ops.docker("ps", "--all", "--format", "{{.ID}} {{.Names}}", capture=True)
    return {line for line in ids.splitlines() if "saas-ops-" not in line}


def main():
    with tempfile.TemporaryDirectory(prefix="saas-ops-docker-test-") as temp:
        root = Path(temp) / "repo"
        root.mkdir()
        subprocess.run(["git", "init", "-q", str(root)], check=True)
        source = root / "dimadb"
        source.mkdir()
        source.joinpath("dockerfile").write_text('FROM dimadb:latest\nCOPY probe.mjs /ops-probe.mjs\nCMD ["node", "/ops-probe.mjs"]\n')
        source.joinpath("probe.mjs").write_text("import http from 'node:http'; http.createServer((q,r)=>{r.writeHead(200,{'Content-Type':'application/json'});r.end(JSON.stringify({ok:true}));}).listen(80,'0.0.0.0');\n")
        ops = FixtureOps(root, Path(temp) / "state")
        ops.initialize()
        before = production_ids(ops)
        volumes_before = ops.docker("volume", "ls", "--quiet", capture=True).splitlines()
        run_id = user_run_id = None
        fixtures = Path(temp) / "fixtures"
        (fixtures / "nested").mkdir(parents=True)
        (fixtures / "nested" / "seed.json").write_text("{}")
        try:
            ops.build("dimadb")
            run_id = next(p.name for p in ops.state.iterdir() if p.is_dir())
            check = root / "check.mjs"
            check.write_text("import assert from 'node:assert/strict'; const r=await fetch('http://127.0.0.1/api/health'); assert.deepEqual(await r.json(),{ok:true}); console.log('Fixture behavior passed');")
            ops.verify(run_id, check)
            assert ops.load(run_id)[1]["status"] == "verified"
            assert ops.load(run_id)[1]["resources"] == []
            check.write_text("""import net from 'node:net';
import assert from 'node:assert/strict';
async function ping() {
  return await new Promise((resolve, reject) => {
    const s = net.createConnection({host:'redis',port:6379}, () => s.write('*1\\r\\n$4\\r\\nPING\\r\\n'));
    s.setTimeout(1000, () => s.destroy(new Error('timeout')));
    s.once('data', data => { s.destroy(); resolve(data.toString()); });
    s.once('error', reject);
  });
}
let response;
for(let n=0;n<15;n++) { try {response=await ping();break;} catch {await new Promise(r=>setTimeout(r,500));} }
assert.equal(response, '+PONG\\r\\n');
console.log('Disposable Redis responded over the isolated network');
""")
            ops.verify(run_id, check, dependencies=("redis",))
            assert ops.load(run_id)[1]["resources"] == []
            check.write_text(WRITES_FIXTURES)
            ops.verify(run_id, check, fixtures=fixtures)  # root image, no capabilities
            assert ops.load(run_id)[1]["status"] == "verified"
            # Same probe with a USER the host does not have (alpine's guest, uid 405). The umask makes probe.mjs 0600.
            source.joinpath("dockerfile").write_text('FROM dimadb:latest\nCOPY --chmod=0644 probe.mjs /ops-probe.mjs\nUSER guest\nCMD ["node", "/ops-probe.mjs"]\n')
            ops.build("dimadb")
            user_run_id = next(p.name for p in ops.state.iterdir() if p.is_dir() and p.name != run_id)
            ops.verify(user_run_id, check, fixtures=fixtures)
            assert ops.load(user_run_id)[1]["status"] == "verified"
            assert ops.load(user_run_id)[1]["resources"] == []
            check.write_text("process.exit(17)")
            try:
                ops.verify(run_id, check)
            except mod.OpsError:
                pass
            else:
                raise AssertionError("Failed check was accepted")
            assert ops.load(run_id)[1]["status"] == "verify-failed"
            assert ops.load(run_id)[1]["resources"] == []
            try:
                ops.deploy(run_id)
            except mod.OpsError:
                pass
            else:
                raise AssertionError("Failed/unrelated fixture allowed to deploy")
        finally:
            for created in (run_id, user_run_id):
                if created:
                    ops.cleanup(created)
            assert production_ids(ops) == before, "Production container identities changed"
            assert ops.docker("volume", "ls", "--quiet", capture=True).splitlines() == volumes_before, "Temporary volumes remain"
            remaining = ops.docker("ps", "--all", "--filter", "label=" + mod.OWNER + ".repo=" + ops.repo_id, "--quiet", capture=True)
            assert not remaining.strip(), "Fixture containers remain"
        print("Real Docker: build, startup, passing/failing behavior checks, writable fixtures (root and USER images), "
              "deployment refusal, cleanup passed; production containers unchanged.")


if __name__ == "__main__":
    os.umask(0o077)
    main()
