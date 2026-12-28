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
