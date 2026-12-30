<p align="center"><img src="assets/logo/sidera.svg" width="96" height="96" alt="sidera: a white four-pointed star with an S cut out of it, in a starry sky"></p>

# sidera-openstack-plugin

The OpenStack plugin of [sidera](https://github.com/dihedron/sidera): courses that work with what a project has in an OpenStack cloud, through its APIs.

The design is in sidera's repository: [sidera-openstack-plugin.md](https://github.com/dihedron/sidera/blob/main/.specs/sidera-openstack-plugin.md).

## Status

Version 0.3.0, a preview, for trying the plugin out and commenting on it. Until 1.0.0, its operations and their arguments may change between releases. It needs sidera 0.19.0 or later, and its packages for Linux 0.23.0.

New in 0.3.0:

- **What was asked of the cloud**: with sidera 0.26.0 or later, the page of a run shows every request of an operation as a `curl` command, with its answer, and the secrets masked. An older sidera works as before, without them.
- **An icon and the details of the version** in the Windows binary.

Before upgrading:

- The operations have not changed. Install the plugin in each project: `sidera plugin install openstack@0.3.0 FILE`, or without the version and the file from a package.
- The run keeps the requests and the answers with its events: whoever may see a run can read them.

New in 0.2.0:

- **Packages for Linux**: `.deb`, `.rpm` and `.apk`, for amd64 and arm64. They put the plugin where `sidera plugin install openstack` finds it, without a version or a file. A package alone, or its upgrade, changes no project: each one pins the plugin in its `sidera.lock`, as before.

Before upgrading:

- Nothing else has changed. The archive installs as before: `sidera plugin install openstack@0.2.0 FILE`.
- The packages need sidera 0.23.0 or later, installed from its own package.

New in 0.1.0:

- **What a project has, kept as a course says**: networks, subnets, routers, security groups, ports, floating IPs, key pairs, volumes, server groups and servers. A second run changes nothing, and what the plugin did not make is read, but never changed or deleted.
- **The states of a server**: running, shut down, powered off, paused and shelved.
- **The rest of the API**: `openstack.object` for what has no operation of its own, and `openstack.info`, `openstack.list`, `openstack.query` and `openstack.console` to read.
- **The fleet**: the servers of a project as a source of hosts, with the host keys from their consoles.

Known limits: it was tried on DevStack only, with Keystone, Nova, Neutron, Glance and Cinder, and not on a public cloud. There are no operations of their own for images, load balancers, DNS and object storage.

## Use

```python
load("@op//openstack", "openstack")

REQUIRES = requires(sidera = "[0.19.0,)", plugins = {"openstack": "[0.1.0,)"})

def main(ctx):
    os = openstack.connect(
        auth_url = "https://keystone.example.org:5000/v3",
        credential_id = "2b85646eaeb2440c855329abd7563cf9",
        credential_secret = secret("env:OS_SECRET"),
        region = "RegionOne", owner = "sidera-web",
    )
    openstack.network(os, name = "web")
    openstack.subnet(os, name = "web", network = "web", cidr = "10.0.0.0/24")
    openstack.router(os, name = "out", external_network = "public", subnets = ["web"])
    openstack.security_group(os, name = "web", rules = [
        {"protocol": "tcp", "ports": "443", "remote": "0.0.0.0/0"},
        {"protocol": "any", "remote": "web"},
    ])
    web = openstack.server(os, name = "web-1", image = "debian-13", flavor = "m1.small",
        networks = ["web"], security_groups = ["web"], key_pair = "ops", wait = "ssh_keys", _timeout = "10m")
    log.info(web.out.address, web.out.host_keys)
    www = openstack.floating_ip(os, name = "www", network = "public")

    down = openstack.list(os, kind = "server", filter = {"status": "SHUTOFF"})
    return www.out.address, [server["name"] for server in json.decode(down.out.json)]
```

- **Sign-in:** an application credential, which belongs to one project and can expire, or `user`, `password` and `project`. The arguments are the only source: no `clouds.yaml` and no `OS_*` variables.
- **The token** is made at the first operation, stays in memory, and is revoked at the end of the run.
- **TLS** is required, for Keystone and for every address of its catalog; `ca_cert` is for a cloud with a CA of its own.
- **Marks:** with `owner`, what the plugin makes gets a tag, and what lacks it is never changed or deleted.
- **Host keys:** `wait = "ssh_keys"` reads those of a new server from its console, through the API, so that the first SSH connection is already checked.
- **Fleet:** `fleet: [plugin:openstack]` in `sidera.yaml` makes hosts of the servers of a project, with their groups, variables and host keys from the metadata.
- **Creations** are never sent twice: when an answer is lost, the plugin finds what it made by the key of the call.
- **Names or IDs:** two objects of one name are the error `ambiguous`, with their IDs.

`sidera operation show openstack.list` lists the arguments of an operation.

## Build

```bash
make            # lint, then build for the current platform into dist/
make test       # tests with coverage and the race detector
make lab        # the operations against a DevStack (AGENTS.md)
make lab-course # sidera makes a server there and logs in to it over SSH
make docs       # the manual, into build/docs/
make help       # every target
```

Building needs Go (the version in `go.mod`), [GoReleaser](https://goreleaser.com) v2 and golangci-lint v2.14. To try the binary in a project: `sidera plugin install openstack@VERSION FILE`, with the version that `FILE version` prints.

[RELEASING.md](RELEASING.md) says how a release is made.

## License

AGPL-3.0-only; see [LICENSE](LICENSE). gophercloud, the client of OpenStack that the plugin links, is under the Apache License 2.0.
