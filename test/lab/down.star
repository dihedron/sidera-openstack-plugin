"""Takes away what up.star has made, and checks that nothing with its mark is left."""

load("@op//local", "local")
load("@op//openstack", "openstack")
load("//cloud.star", "NAME", "OWNER", "cloud")

REQUIRES = requires(sidera = "[0.19.0,)", plugins = {"openstack": "[0.0.1,)"})

def main(ctx):
    """Deletes the server and all that came with it.

    Fails:
      When something with the mark of the lab is left.
    """
    os = cloud()
    openstack.server(os, name = NAME, state = "absent", _timeout = "5m")
    openstack.floating_ip(os, name = NAME, state = "absent")
    openstack.port(os, name = NAME, state = "absent")
    openstack.router(os, name = NAME, state = "absent")
    openstack.security_group(os, name = NAME, state = "absent")
    openstack.network(os, name = NAME, state = "absent")
    key = local.read(src = "secrets/lab.pub").out.content.strip()
    openstack.key_pair(os, name = NAME, public_key = key, state = "absent")
    if ctx.mode == "check":
        return
    for kind in ["server", "floating_ip", "port", "router", "security_group", "network", "subnet"]:
        for o in json.decode(openstack.list(os, kind = kind).out.json):
            if "sidera:" + OWNER in o.get("tags", []) or o.get("metadata", {}).get("sidera_owner") == OWNER:
                fail("a %s is left: %s" % (kind, o["id"]))
