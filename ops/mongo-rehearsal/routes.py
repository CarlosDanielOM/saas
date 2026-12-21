"""Loopback-only routing rehearsal against the running proxy's *image*.
No production mounts, proxy configuration, ports, credentials or application.
"""
import json
from pathlib import Path
import tempfile

from rehearse import HERE, docker, sandbox

HOSTS = ["domdimabot.com", "api.domdimabot.com", "mcp.domdimabot.com",
         "subscriptions.domdimabot.com", "dbs.domdimabot.com", "admin.domdimabot.com", "www.domdimabot.com"]


def proxy_config(maintenance):
    port = 8099 if maintenance else 8098
    # EBS must keep authenticating requests while its two API upstreams
    # point at the same receiver. Only the API fallback crosses this proxy.
    return f"""
user nobody nogroup;
pid /tmp/test-nginx.pid;
error_log /tmp/test-nginx.log;
worker_processes 1;
events {{ worker_connections 128; }}
http {{
    access_log off;
    client_body_temp_path /tmp/body;
    proxy_temp_path /tmp/proxy;
    fastcgi_temp_path /tmp/fastcgi;
    uwsgi_temp_path /tmp/uwsgi;
    scgi_temp_path /tmp/scgi;
    server {{
        listen 127.0.0.1:8081;
        server_name {' '.join(HOSTS)};
        set $forward_scheme http;
        set $server 127.0.0.1;
        set $port {port};
        location / {{
            proxy_set_header Host $host;
            proxy_http_version 1.1;
            proxy_set_header Upgrade $http_upgrade;
            proxy_set_header Connection $http_connection;
            proxy_pass $forward_scheme://$server:$port$request_uri;
        }}
    }}
    server {{
        listen 127.0.0.1:8081;
        server_name dimafx.domdimabot.com;
        location / {{ return 200 'ebs'; }}
    }}
}}
"""


def main():
    def image(name):
        return docker("inspect", "--type=container", "--format={{.Image}}", name).decode()
    with sandbox(image("NPM"), "none", "256m") as proxy, \
            sandbox(image("dima-server"), "container:" + proxy, "512m") as node, \
            tempfile.TemporaryDirectory(dir=HERE.parents[1] / "tmp") as work:
        docker("cp", str(HERE.parent / "mongo-maintenance/src"), node + ":/app/maintenance")
        docker("cp", str(HERE / "routes.mjs"), node + ":/app/")
        docker("exec", "-d", node, "node", "routes.mjs", "serve")
        file = Path(work) / "nginx.conf"
        for step in ("before", "maintenance", "restored"):
            file.write_text(proxy_config(step == "maintenance"))
            docker("cp", str(file), proxy + ":/tmp/nginx.conf")
            command = ["exec", proxy, "/usr/sbin/nginx", "-e", "/tmp/test-nginx.log", "-c", "/tmp/nginx.conf"]
            docker(*command, "-t")
            docker(*command, *([] if step == "before" else ["-s", "reload"]))
            docker("exec", node, "node", "routes.mjs", step, json.dumps(HOSTS))
            print("Synthetic routes passed", step)


if __name__ == "__main__":
    main()
