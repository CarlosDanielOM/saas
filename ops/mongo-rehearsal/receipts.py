"""Integration test only. Use compiled API code, no app boot or real providers."""
from rehearse import HERE, SOURCE, docker, sandbox


def main():
    image = docker("inspect", "--type=container", "--format={{.Image}}", "dima-server").decode()
    with sandbox(SOURCE, "none", "1g") as mongo, sandbox(image, "container:" + mongo, "1g") as client:
        docker("exec", mongo, "mongod", "--bind_ip", "127.0.0.1", "--wiredTigerCacheSizeGB", "0.25",
               "--logpath", "/tmp/mongod.log", "--fork")
        docker("cp", str(HERE / "receipts.mjs"), client + ":/app/")
        docker("cp", str(HERE.parent / "mongo-maintenance/src"), client + ":/app/maintenance")
        docker("cp", str(HERE.parents[1] / "dimafx/server/src/services/dimabot-client.ts"), client + ":/app/")
        print(docker("exec", client, "node", "receipts.mjs").decode())


if __name__ == "__main__":
    main()
