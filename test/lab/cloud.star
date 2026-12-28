"""The cloud of the lab, from what the module devstack of the library wrote."""

load("@op//local", "local")
load("@op//openstack", "openstack")

REQUIRES = requires(sidera = "[0.19.0,)", plugins = {"openstack": "[0.0.1,)"})

# What the lab makes has this name and this mark: it touches nothing else.
NAME = "sidera-plugin-lab-ssh"

# The mark, the owner of the endpoint.
OWNER = NAME

def cloud():
    """Gives the endpoint of the cloud.

    Returns:
      endpoint: the cloud of secrets/connection.json, with OWNER as its owner.
    """
    at = json.decode(local.read(src = "secrets/connection.json").out.content)
    return openstack.connect(
        auth_url = at["auth_url"],
        credential_id = at["credential_id"],
        credential_secret = secret("file:secrets/credential.secret"),
        ca_cert = secret("file:secrets/ca.crt"),
        region = at["region"],
        owner = OWNER,
    )
