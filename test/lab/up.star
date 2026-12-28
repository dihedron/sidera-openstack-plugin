"""The lab of the plugin: a server that this course makes, and logs in to over SSH.

The key of the server comes from its console, through the API of the cloud. The way
to it goes through the machine of the cloud, as its floating IPs are known only there.
"""

load("@op//cmd", "cmd")
load("@op//local", "local")
load("@op//openstack", "openstack")
load("//cloud.star", "NAME", "OWNER", "cloud")

REQUIRES = requires(sidera = "[0.19.0,)", plugins = {"openstack": "[0.0.1,)"})

def main(ctx):
    """Makes the server and its network, and logs in to it with the key of its console.

    Returns:
      struct: owner, the mark; address, the floating IP; and hostname, what the server
        calls itself. None in a simulation.

    Fails:
      When the server answers with another name than the one that it was given.
    """
    os = cloud()
    key = local.ssh_key(dest = "secrets/lab", comment = NAME)
    openstack.key_pair(os, name = NAME, public_key = key.out.public_key)
    openstack.network(os, name = NAME)
    openstack.subnet(os, name = NAME, network = NAME, cidr = "10.77.20.0/24")
    openstack.router(os, name = NAME, external_network = "public", subnets = [NAME])
    openstack.security_group(os, name = NAME, rules = [{"protocol": "tcp", "ports": "22", "remote": "172.24.4.0/24"}])
    openstack.port(os, name = NAME, network = NAME, security_groups = [NAME])
    address = openstack.floating_ip(os, name = NAME, network = "public", port = NAME).out.address
    server = openstack.server(
        os,
        name = NAME,
        image = "ubuntu-24.04",
        flavor = "ds1G",
        ports = [NAME],
        key_pair = NAME,
        wait = "ssh_keys",
        metadata = {"sidera_user": "ubuntu", "sidera_groups": "lab", "sidera_var_tier": "front"},
        _timeout = "10m",
    )
    if ctx.mode == "check":
        return None  # there is no server to log in to
    h = host(NAME, address = address, user = "ubuntu", host_key = server.out.host_keys, ssh_key = secret("file:secrets/lab"), jump = "devstack")
    name = retry(lambda: cmd.query(h, script = "cat /etc/hostname").out.stdout.strip(), attempts = 8, delay = "2s")
    if name != NAME:
        fail("the server says that it is %r" % name)
    return struct(owner = OWNER, address = address, hostname = name)
