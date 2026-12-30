#!/usr/bin/env bash
# The lab with sidera itself: a course makes a server on the DevStack of the module
# library, logs in to it over SSH with the host key read from its console, and another
# takes everything away. Each runs twice, and the second run changes nothing.
#
#   test/lab/run.sh STATE     the directory of the DevStack: fleet.star and secrets/
#
# SIDERA is the sidera to use, 0.26.0 or later; default: the one in the PATH.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
state=$(cd "${1:?want the directory of the DevStack}" && pwd)
sidera=${SIDERA:-sidera}

project=$(mktemp -d)
made=
# finish takes the server away also when a check has failed
finish() {
	if [ -n "$made" ]; then "$sidera" course apply down.star || true; fi
	rm -rf "${project:?}"
}
trap finish EXIT
(cd "$here/../.." && go build -trimpath -ldflags "-X github.com/dihedron/sidera-openstack-plugin/pkg/metadata.VersionPatch=1" -o "$project/plugin" ./cmd/sidera-openstack)
# its plugins and logbook are not those of the user
export XDG_DATA_HOME="$project/data" XDG_STATE_HOME="$project/state" XDG_CACHE_HOME="$project/cache"
cd "$project"
cp "$here"/*.star "$here/sidera.yaml" .
mkdir -m 700 secrets
cp "$state"/secrets/devstack/{connection.json,credential.secret,ca.crt} secrets/
cp "$state/secrets/ssh" secrets/devstack
chmod 600 secrets/*
# the machine of the cloud is the way to the servers; its key is now in secrets/devstack
sed 's#secret("file:[^"]*")#secret("file:secrets/devstack")#' "$state/fleet.star" > fleet.star
# where the cloud is goes into the settings of the fleet source
sed -i "s#AUTH_URL#$(jq -er .auth_url secrets/connection.json)#; s#CREDENTIAL_ID#$(jq -er .credential_id secrets/connection.json)#" sidera.yaml
"$sidera" plugin install openstack@0.0.1 ./plugin

# unchanged FILE: fails unless the run whose output is in FILE changed nothing
unchanged() {
	if grep -qE '(^|[^0-9])[1-9][0-9]* changed' "$1"; then
		echo "the second run changed something" >&2
		exit 1
	fi
}

"$sidera" course simulate up.star
made=yes
"$sidera" course apply up.star
# the events have the requests, and neither the credential nor the password that Nova made
events=$(cat .sidera/runs/*/events.jsonl)
grep -q '"adminPass\\": \\"\*\*\*' <<<"$events" || { echo "the request for the server is not in the events" >&2; exit 1; }
if grep -qF -f <(grep . secrets/credential.secret) <<<"$events"; then
	echo "the credential is in the events" >&2
	exit 1
fi
"$sidera" course apply up.star | tee again.txt
unchanged again.txt
"$sidera" fleet show -f plugin:openstack | tee hosts.txt
grep -q sidera-plugin-lab-ssh hosts.txt
"$sidera" course apply down.star
made=
"$sidera" course apply down.star | tee again.txt
unchanged again.txt
