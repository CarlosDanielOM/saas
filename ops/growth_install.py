"""First installation only. Called under the saas-ops lock, never for a running service."""
import os
from pathlib import Path
import re
import secrets


def _postgres(ops, recovery=None):
    db = ops.inspect("container", "postgres")
    labels = db["Config"]["Labels"]
    if (labels.get("com.docker.compose.project"), labels.get("com.docker.compose.service")) != ("databases", "postgres"):
        raise ValueError("Unexpected Postgres ownership")
    if not db["State"]["Running"] or "databases" not in db["NetworkSettings"]["Networks"]:
        raise ValueError("Production Postgres is unavailable")
    user = dict(item.split("=", 1) for item in db["Config"]["Env"] if "=" in item).get("POSTGRES_USER") or "postgres"

    def query(sql):
        return ops.docker("exec", "-i", db["Id"], "psql", "-X", "-v", "ON_ERROR_STOP=1",
                          "-U", user, "-d", "postgres", "-At", stdin_text=sql, capture=True, timeout=30).strip()

    if query("""SELECT EXISTS (SELECT FROM pg_roles WHERE rolname='growth_app')
                OR EXISTS (SELECT FROM pg_database WHERE datname='growth');""") != "f":
        if recovery and _identity(query) == recovery:
            return None
        raise ValueError("Existing growth database or role. Inspect the prior installation, never reprovision it.")
    return query


def _identity(query):
    identity = query("""SELECT system_identifier, d.oid, r.oid
        FROM pg_control_system(), pg_database d JOIN pg_roles r ON r.oid=d.datdba
        WHERE d.datname='growth' AND r.rolname='growth_app'
          AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
          AND NOT EXISTS (SELECT FROM aclexplode(coalesce(d.datacl,acldefault('d',d.datdba))) WHERE grantee=0);""")
    if not re.fullmatch(r"[0-9]+\|[0-9]+\|[0-9]+", identity):
        raise ValueError("Growth database ownership or privileges changed")
    return identity


def prepare(ops, target):
    """Generate credentials once, before Compose configuration is sealed at build."""
    ops.production_root()
    if ops.target_container(target):
        raise ValueError("Growth already installed")
    _postgres(ops)
    path = ops.root / target.project / ".env"
    with os.fdopen(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "w") as file:
        file.write(f"DATABASE_URL=postgres://growth_app:{secrets.token_hex(32)}@postgres:5432/growth?sslmode=disable\n")
        for key in ("GROWTH_READ_KEY", "GROWTH_INGEST_KEY"):
            file.write(f"{key}={secrets.token_hex(32)}\n")
    print("Created private growth environment. Next: scripts/saas-ops plan growth")


def provision(ops, target, config, recovery=None):
    ops.production_root()
    if target.project != "dima-growth" or ops.target_container(target):
        raise ValueError("Growth installation requires an absent target")
    service = config["services"]["growth"]
    env = service["environment"]
    if service.get("ports") or service.get("volumes") or set(service["networks"]) != {"databases"}:
        raise ValueError("Growth must be private and mount-free")
    match = re.fullmatch(r"postgres://growth_app:([0-9a-f]{64})@postgres:5432/growth\?sslmode=disable", env["DATABASE_URL"])
    if not match or not all(re.fullmatch("[0-9a-f]{64}", env[key]) for key in ("GROWTH_INGEST_KEY", "GROWTH_READ_KEY")):
        raise ValueError("Unexpected initial growth credentials")
    if env["GROWTH_INGEST_KEY"] == env["GROWTH_READ_KEY"]:
        raise ValueError("Initial growth keys must differ")
    compose = Path("/root/databases/docker-compose.yaml")
    before = compose.read_bytes()
    query = _postgres(ops, recovery)
    if query is None:
        print("Reusing the verified database from the rolled-back growth installation")
        return recovery
    # The credentials were saved before provisioning. Never drop/rotate on a partial failure.
    query(f"""CREATE ROLE growth_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD '{match[1]}' CONNECTION LIMIT 10;
CREATE DATABASE growth OWNER growth_app ENCODING 'UTF8' TEMPLATE template0;
REVOKE ALL ON DATABASE growth FROM PUBLIC;
GRANT CONNECT, TEMPORARY ON DATABASE growth TO growth_app;
""")
    if compose.read_bytes() != before:
        raise ValueError("Database Compose changed during growth installation")
    return _identity(query)
