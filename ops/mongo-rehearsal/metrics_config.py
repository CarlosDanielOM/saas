"""Render only. No filesystem, shell, credential generation or implicit environment.
The migration operator supplies the verified monitor secret and a private copy
of the generated analytics environment after config-begin. Never print output.
"""
import re


def render(environment: bytes, password: bytes, *, private_network=False) -> bytes:
    # Preserve the existing bootstrap's hex credential format and unquoted
    # one-line dotenv values. Refuse ambiguous inputs or a second switch.
    if not re.fullmatch(rb"[0-9a-f]{64}", password):
        raise ValueError("Expected a newly provisioned monitor password in bootstrap format")
    key = b"MONGO_METRICS_URI"
    lines = environment.splitlines(keepends=True)
    matches = [i for i, line in enumerate(lines) if key in line]
    if len(matches) != 1:
        raise ValueError("Missing or ambiguous monitor setting")
    index = matches[0]
    old = lines[index]
    prefix = key + b"=mongodb://observability_monitor:"
    if not re.fullmatch(prefix + rb"[0-9a-f]{64}@mongodb:27017/domdimabot\?authSource=admin\n?", old):
        raise ValueError("Unexpected baseline monitor setting")
    if password in old:
        raise ValueError("Reusing the source credential is forbidden")
    lines[index] = (prefix + password + b"@10.10.0.21:27017/domdimabot?authSource=admin"
                    b"&replicaSet=rs0"
                    + (b"" if private_network is True else b"&tls=true&tlsCAFile=/run/secrets/mongo-ca.pem")
                    + (b"\n" if old.endswith(b"\n") else b""))
    return b"".join(lines)
