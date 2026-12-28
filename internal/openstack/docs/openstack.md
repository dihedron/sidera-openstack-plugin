# openstack.info

Reads an object of the project: a network, a subnet, a router, a security group, a port, a floating IP, a key pair, a volume, a server group, a server, an image or a flavor.

It is found by its name or its ID. Networks, subnets, images and flavors that others share with the project are found too. An object that is not there is an answer, and not a failure: exists is then False. For what has no kind here use openstack.query.

Fails:
  With ambiguous when two objects have the name: the message has their IDs. With forbidden when the cloud refuses the credential, or the credential may not read this. With endpoint_unreachable when the cloud does not answer, or its certificate is not trusted. With openstack for anything else that the cloud refuses.

Example:
  image = openstack.info(os, kind = "image", name = "debian-13")
  if image.out.exists:
      log.info(json.decode(image.out.json)["status"])

# openstack.list

Lists the objects of a kind, all pages of them.

The filter names fields of the object, as the API gives them, and the text that each must have: true and false for a boolean. Every field must match, and in full. The list is an error when it is longer than limit, so that a course never works on part of it.

Fails:
  With invalid_argument when the filter names a field that no object has. With precondition when there are more objects than limit. With forbidden when the cloud refuses the credential, or the credential may not read this. With endpoint_unreachable when the cloud does not answer. With openstack for anything else that the cloud refuses.

Example:
  down = openstack.list(os, kind = "server", filter = {"status": "SHUTOFF"})
  for server in json.decode(down.out.json):
      log.info(server["name"])

# openstack.query

Reads any path of a service, with GET.

The path is under the address that the catalog has for the service, with the version of the API in it for compute, network, volume and image. A path that is not there is an answer, and not a failure: exists is then False. It reads one page: a list that goes on has a link to the next one.

Fails:
  With invalid_argument when the path starts with a slash or leaves the service. With not_found when the cloud has no such service. With forbidden when the cloud refuses the credential, or the credential may not read this. With endpoint_unreachable when the cloud does not answer. With openstack for anything else that the cloud refuses.

Example:
  limits = json.decode(openstack.query(os, service = "compute", path = "limits").out.json)
  free = limits["limits"]["absolute"]["maxTotalCores"] - limits["limits"]["absolute"]["totalCoresUsed"]

# openstack.network

Keeps a network of the project as the course says, or absent.

Only the arguments that the course gives are compared and changed. A network that is deleted takes its subnets with it, and one that still has ports is not deleted. A network that another project shares is not found here: a course uses it, and never changes it.

Fails:
  With ambiguous when two networks have the name. With precondition when the endpoint has an owner and the network lacks its tag, when it is half made by another run, or when it is in use. With concurrent_modification when somebody else changed it meanwhile: run the course again. With quota when the project may not have another. With forbidden when the credential may not do this, such as external or shared in most clouds.

Example:
  openstack.network(os, name = "web", description = "the web servers")

# openstack.subnet

Keeps a subnet of a network as the course says, or absent.

The network and the range are needed to make it, and never change after that. The other arguments that the course gives are compared and changed; the lists are complete. The name servers are asked in the order of the list, so their order counts.

Fails:
  With invalid_argument when the range is not one, or network or cidr is missing to make it. With not_found when there is no such network. With precondition when it is on another network or has another range, when the endpoint has an owner and the subnet lacks its tag, or when a port or a router uses what would go. With concurrent_modification when somebody else changed it meanwhile: run the course again. With openstack for anything else that the cloud refuses, such as a range that overlaps another one.

Example:
  openstack.subnet(os, name = "web", network = "web", cidr = "10.0.0.0/24", dns = ["192.0.2.53"], pools = ["10.0.0.100-10.0.0.199"])

# openstack.router

Keeps a router as the course says, with the subnets it joins, or absent.

The list of subnets is complete: the router leaves the others. New subnets come first and old ones go last, so that a route always has the subnet of its next hop. An absent router first loses its routes and leaves its subnets, which stay.

Fails:
  With not_found when there is no such network or subnet. With precondition when the endpoint has an owner and the router lacks its tag, or when a floating IP needs the subnet that it would leave. With concurrent_modification when somebody else changed it meanwhile: run the course again. With quota when the project may not have another. With openstack for anything else that the cloud refuses.

Example:
  openstack.router(os, name = "out", external_network = "public", subnets = ["web"])

# openstack.security_group

Keeps a security group and its rules as the course says, or absent.

The list of rules is complete: rules that it does not have are removed, after the new ones are added. OpenStack gives a new group two rules that let everything out; they stay unless the list has a rule with the direction egress. A rule that lets traffic in must say from where: the whole internet is written 0.0.0.0/0, and ::/0 for IPv6. A rule for a group stands for two, for IPv4 and for IPv6. The group may name itself.

Fails:
  With invalid_argument when a rule is wrong: then nothing is made. With not_found when a rule names a group that is not there. With precondition when the endpoint has an owner and the group lacks its tag, or when a port uses the group to delete. With concurrent_modification when somebody else changed it meanwhile: run the course again. With quota when the project may not have another group or rule.

Example:
  openstack.security_group(os, name = "web", rules = [
      {"protocol": "tcp", "ports": "443", "remote": "0.0.0.0/0"},
      {"protocol": "tcp", "ports": "22", "remote": "192.0.2.0/24"},
      {"protocol": "any", "remote": "web"},
  ])

# openstack.port

Keeps a port of a network as the course says, or absent.

A port made before its server gives the server a fixed address, and stays when the server goes. The network is needed to make it, and never changes after that. The lists that the course gives are complete. The output has the first address.

Fails:
  With invalid_argument when an address is not one, or network is missing to make it. With not_found when there is no such network or security group. With precondition when it is on another network, or when the endpoint has an owner and the port lacks its tag. With concurrent_modification when somebody else changed it meanwhile: run the course again. With quota when the project may not have another. With openstack for anything else that the cloud refuses, such as an address that is taken.

Example:
  vip = openstack.port(os, name = "vip", network = "web", addresses = ["10.0.0.50"], security_groups = ["web"])

# openstack.floating_ip

Keeps a floating IP, and what it leads to, as the course says, or absent.

A floating IP has no name, so its description holds the one that the course gives. It leads to a port, or to the only port of a server. It keeps its address while it leads nowhere. The output has the address.

Fails:
  With invalid_argument when both port and server are given, or network is missing to make it. With not_found when there is no such network, port or server. With precondition when it is from another network, when the server has no port or more than one, or when the endpoint has an owner and the floating IP lacks its tag. With concurrent_modification when somebody else changed it meanwhile: run the course again. With quota when the project may not have another. With openstack for anything else that the cloud refuses, such as a port that no router leads to.

Example:
  www = openstack.floating_ip(os, name = "www", network = "public", port = "vip")
  log.info(www.out.address)

# openstack.key_pair

Keeps a key pair for new servers, or absent.

The public key is needed always: a key pair has no mark, so the key says which one the course means. The comment at its end does not count. OpenStack can also make the private key; this operation cannot, so that the private key never leaves its owner.

Fails:
  With invalid_argument when public_key is not a public key. With precondition when a key pair of this name holds another key. With quota when the user may not have another. With forbidden when the credential may not do this.

Example:
  openstack.key_pair(os, name = "ops", public_key = local.read(src = "ops.pub").out.content)

# openstack.volume

Keeps a volume as the course says, or absent.

It ends when the volume can be used, or is gone. The size can grow, also while a server uses the volume; the file system on it does not grow by itself. A volume made from an image keeps the name that the image had.

Fails:
  With invalid_argument when size is missing to make it. With not_found when there is no such image. With precondition when the course asks for less than its size, for another type, image or zone, or to delete it while a server uses it, or when the endpoint has an owner and the volume lacks its mark. With quota when the project may not have another, or so much. With timeout when the volume is not ready in time. With openstack when it ends in an error, or for anything else that the cloud refuses.

Example:
  openstack.volume(os, name = "web-1-data", size = 20)

# openstack.server_group

Keeps a server group, which says how the cloud spreads servers over its hosts, or absent.

The policy is needed to make it, and never changes after that. A server joins the group when it is made. A server group has no mark of its owner: it is deleted only when no server is in it.

Fails:
  With invalid_argument when policy is missing to make it. With precondition when it has another policy, or when a server is in the group to delete. With quota when the project may not have another. With openstack for anything else that the cloud refuses.

Example:
  openstack.server_group(os, name = "db", policy = "anti-affinity")

# openstack.server

Keeps a server running, stopped, off, paused or shelved, as the course says, or absent.

A stopped server had time to shut down: Nova asks its system, and cuts the power after a minute, or what the cloud has set, without saying so. off cuts the power at once, and what was only in memory is lost. Nova has no call for that which leaves a server down, so it is a hard reboot and then a stop: the system starts again, and its services may run for up to a minute before it is down. A paused server stays in the memory of its host, and does not run. A shelved one is shut down and stored as an image of the project, and its host is freed; its disks, volumes and addresses stay, but not an ephemeral or a swap disk. running brings it back from any of them. A server that is down is both stopped and off.

A new server ends the operation when it is active or, with wait = "ssh_keys", when its host keys are known: cloud-init prints them on the console at the first start, and the plugin reads them there, through the API and over TLS, and keeps those of the kinds Ed25519 and ECDSA in the metadata. Only the call that makes the server reads them: later, whoever is root there can print any. The security groups, the volumes and the metadata can change later, and each list is complete. An absent server is waited for until it is gone; the volumes that the course gave, its ports and its floating IP stay.

Fails:
  With invalid_argument when image or flavor is missing to make it, or a key of the metadata is the plugin's. With not_found when something that it names is not there. With precondition when it has another image, flavor, network or port, when it is paused by the course while it is down or shelved, when somebody rescued or resized it, when ssh_keys is asked for a server that another call made without, or when the endpoint has an owner and the server lacks its mark. With quota when the project may not have so much. With timeout when it is not ready in time: it stays, and the next run finds it. With openstack when it ends in the state ERROR, with the reason that the cloud gives, or for anything else that the cloud refuses.

Example:
  web = openstack.server(os, name = "web-1", image = "debian-13", flavor = "m1.small",
      networks = ["web"], security_groups = ["web"], key_pair = "ops", wait = "ssh_keys")
  log.info(web.out.address, web.out.host_keys)
  openstack.server(os, name = "web-1", state = "shelved", _timeout = "15m")

# openstack.console

Reads the end of the console's log of a server, to see why it does not start.

Some images print there the password that they give to a user, and the output of an operation goes into the logbook: ask for few lines.

Fails:
  With not_found when there is no such server. With precondition when it has no console yet. With forbidden when the credential may not do this. With openstack for anything else that the cloud refuses.

Example:
  log.info(openstack.console(os, server = "web-1", lines = 20).out.text)

# openstack.object

Keeps an object of a kind that has no operation of its own, such as a DNS zone or a load balancer.

It works with any collection that follows the common pattern of OpenStack: a list that takes ?name=, a creation by POST, a change by PUT or PATCH, and a deletion by DELETE. The answer of the list has the objects under the last word of path, with _ for -. Only the fields of body are compared, and a list in any order. The operation does not wait for an object that the service still works on: use retry around openstack.query for that.

Fails:
  With invalid_argument when path is not a collection under the address of the service, or a body is not a JSON object or has a name. With not_found when the cloud has no such service or collection. With precondition when the object is in use or still being changed, or when the endpoint has an owner and the object has neither the tag sidera:OWNER nor the metadata sidera_owner: give it with create_body. With quota when the project may not have another. With openstack when the answer has not the expected form, or for anything else that the cloud refuses.

Example:
  openstack.object(os, service = "dns", path = "v2/zones", name = "example.org.", update = "PATCH",
      body = json.encode({"email": "ops@example.org", "ttl": 3600}))
