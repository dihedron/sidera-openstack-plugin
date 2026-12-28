<p align="center"><img src="assets/logo/sidera.svg" width="96" height="96" alt="sidera: a white four-pointed star with an S cut out of it, in a starry sky"></p>

# sidera-openstack-plugin

The OpenStack plugin of [sidera](https://github.com/dihedron/sidera): courses that work with what a project has in an OpenStack cloud, through its APIs.

The design is in sidera's repository: [sidera-openstack-plugin.md](https://github.com/dihedron/sidera/blob/main/.specs/sidera-openstack-plugin.md).

## Status

In development: there is no release yet. What works today is the endpoint, `openstack.info`, `openstack.list` and `openstack.query`. Next come the operations that ensure networks, security groups, volumes, key pairs and servers, and the servers of a project as a source of the fleet. It needs sidera 0.19.0 or later.

## Use

```python
load("@op//openstack", "openstack")

REQUIRES = requires(sidera = "[0.19.0,)", plugins = {"openstack": "[0.0.0,)"})

def main(ctx):
    os = openstack.connect(
        auth_url = "https://keystone.example.org:5000/v3",
        credential_id = "2b85646eaeb2440c855329abd7563cf9",
        credential_secret = secret("env:OS_SECRET"),
        region = "RegionOne",
    )
    image = openstack.info(os, kind = "image", name = "debian-13")
    if not image.out.exists:
        fail("the cloud has no image debian-13")
    down = openstack.list(os, kind = "server", filter = {"status": "SHUTOFF"})
    return [server["name"] for server in json.decode(down.out.json)]
```

- **Sign-in:** an application credential, which belongs to one project and can expire, or `user`, `password` and `project`. The arguments are the only source: no `clouds.yaml` and no `OS_*` variables.
- **The token** is made at the first operation, stays in memory, and is revoked at the end of the run.
- **TLS** is required, for Keystone and for every address of its catalog; `ca_cert` is for a cloud with a CA of its own.
- **Names or IDs:** two objects of one name are the error `ambiguous`, with their IDs.

`sidera operation show openstack.list` lists the arguments of an operation.

## Build

```bash
make          # lint, then build for the current platform into dist/
make test     # tests with coverage and the race detector
make lab      # the operations against a DevStack (AGENTS.md)
make docs     # the manual, into build/docs/
make help     # every target
```

Building needs Go (the version in `go.mod`), [GoReleaser](https://goreleaser.com) v2 and golangci-lint v2.14. To try the binary in a project: `sidera plugin install openstack@VERSION FILE`, with the version that `FILE version` prints.

[RELEASING.md](RELEASING.md) says how a release is made.

## License

AGPL-3.0-only; see [LICENSE](LICENSE). gophercloud, the client of OpenStack that the plugin links, is under the Apache License 2.0.
