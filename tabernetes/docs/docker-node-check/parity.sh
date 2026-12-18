#!/bin/bash
# shellcheck disable=SC2154 # here, step and OUT come from check.sh
# parity.sh: the step parity of check.sh. check.sh sources it.
#
# The parity table of issue #98, first slice (docs/product/roadmap.md): the
# same manifest must give the same result on every node. The step runs one
# scenario table on the tab node, on a node in a Web Worker and on the Docker
# node, and compares each result with the expected one:
#
#   svc-ip         a ClusterIP Service by its IP answers
#   svc-name       ... by its short name (search path)
#   svc-fqdn       ... by <svc>.<ns>.svc.cluster.local
#   nodeport       a NodePort Service on the IP of the client's own node
#   headless       a headless Service has one A record per ready pod
#   endpoints      40 requests to a Service with 2 endpoints reach both, in a
#                  random order (kube-proxy in iptables mode), not round robin
#   dns-a          the A record of a Service is its ClusterIP
#   dns-srv        the SRV record of a named port (_http._tcp.<svc>)
#   dns-search     the search path of the pod's /etc/resolv.conf
#   dns-partial    <svc>.<ns> resolves through the search path (wget)
#   nslookup-dots  nslookup of busybox 1.37 uses the search path only for a
#                  name without a dot, so <svc>.<ns> gives NXDOMAIN
#   dns-nxdomain   a name that does not exist gives NXDOMAIN
#
# Cross-node cases (issue #61), only for a Docker node, and only when tab is
# in the list too. The target is the web of the tab node: its pod IP, its
# ClusterIP, and its NodePort on the Docker node. The other columns are n/a.
#
#   cross-svc           a pod of the Docker node to the tab ClusterIP (a
#                       guard: this worked before #61)
#   cross-nodeport-pod  a pod of the Docker node to <node IP>:<tab NodePort>
#   host-pod            a hostNetwork pod of the Docker node to the tab pod IP
#   host-nodeport-lo    ... to 127.0.0.1:<tab NodePort>
#   ext-nodeport        the Docker host to <container IP>:<tab NodePort>
#
# The objects are in parity.yaml, once for each node, in the namespace
# parity-<node>: two busybox httpd behind three Services and a client pod,
# all on that node. The step prints one line per case: PASS when every node
# gives the expected result or a known difference (PARITY_KNOWN below), FAIL
# when one does not. The table is in $OUT/parity.md. A Docker node also gets
# hostclient, a hostNetwork pod.
#
# Env:
#   PARITY_NODES  the nodes (default: tab, a worker node, and the Docker node
#                 when one is joined). Without a worker node the step starts
#                 one with addnode, and removes it at the end.

# The cases in order: name|what|expected result.
PARITY_CASES=(
	"svc-ip|ClusterIP Service by IP|web pod"
	"svc-name|ClusterIP Service by short name|web pod"
	"svc-fqdn|ClusterIP Service by FQDN|web pod"
	"nodeport|NodePort on the client's node IP|web pod"
	"headless|headless Service, A records|2 pod IPs"
	"endpoints|endpoint selection, 40 requests|both, random"
	"dns-a|A record of a Service|ClusterIP"
	"dns-srv|SRV record of a named port|port 80"
	"dns-search|search path in resolv.conf|<ns>.svc.cluster.local svc.cluster.local cluster.local"
	"dns-partial|<svc>.<ns> through the search path|web pod"
	"nslookup-dots|busybox nslookup <svc>.<ns>|NXDOMAIN"
	"dns-nxdomain|name that does not exist|NXDOMAIN"
)

# The cross-node cases (Docker node only), in order: name|what|expected.
PARITY_CROSS_CASES=(
	"cross-svc|pod to the tab ClusterIP|web pod"
	"cross-nodeport-pod|pod to <node IP>:<tab NodePort>|web pod"
	"host-pod|hostNetwork pod to a tab pod IP|web pod"
	"host-nodeport-lo|hostNetwork pod to 127.0.0.1:<tab NodePort>|web pod"
	"ext-nodeport|Docker host to <container IP>:<tab NodePort>|web pod"
)

# Differences that are known and documented: "<case>:<node kind>" ->
# "<result>|<why>". The node kinds are tab, worker and docker. A case that
# gives this result passes as a known difference; any other result fails.
declare -A PARITY_KNOWN=(
	# README.md, "Known differences": nslookup of the tab is not the one of
	# busybox, it uses the search path for every name. Tools and scripts
	# that check names with kubernetes.default rely on it.
	["nslookup-dots:tab"]="ClusterIP|nslookup of the tab uses the search path"
	["nslookup-dots:worker"]="ClusterIP|nslookup of the tab uses the search path"
)

# parity_kind <node>: tab, worker or docker.
parity_kind() {
	case "$1" in
	tab) echo tab ;;
	tab-worker-*) echo worker ;;
	*) echo docker ;;
	esac
}

# parity_exec <node> '<shell command line>' [pod]: runs it in the pod of the
# node (default: client), prints the output.
parity_exec() {
	local out pod=${3:-client}
	out="$(tab run "kubectl exec -n parity-$1 $pod -- sh -c '$2'" 2>&1 | tr -d '\r')"
	printf '$ [%s %s] %s\n%s\n' "$1" "$pod" "$2" "$out" >>"$OUT/$step.txt"
	printf '%s\n' "$out"
}

# parity_get '<kubectl args>': one value from kubectl, without the CR.
parity_get() {
	tab run "kubectl $1" 2>/dev/null | tr -d '\r' | tail -1
}

# parity_backend <output>: "web pod" if the answer is the name of a web pod.
parity_backend() {
	if grep -q '^web-' <<<"$1"; then
		echo "web pod"
	else
		echo "no answer: $(head -1 <<<"$1" | cut -c1-60)"
	fi
}

# parity_order <names...>: how the requests were spread over the endpoints.
parity_order() {
	local -A seen=()
	local n prev="" alternate=1 i=0 bad=0
	for n in "$@"; do
		case "$n" in
		web-*) seen[$n]=1 ;;
		*) bad=$((bad + 1)) ;;
		esac
		# Round robin over two endpoints alternates: a b a b ...
		if [ $i -gt 0 ] && [ "$n" = "$prev" ]; then alternate=0; fi
		prev=$n i=$((i + 1))
	done
	if [ $bad -gt 0 ]; then
		echo "$bad of $i failed"
	elif [ ${#seen[@]} -lt 2 ]; then
		echo "one endpoint only"
	elif [ $alternate = 1 ]; then
		echo "both, round robin"
	else
		echo "both, random"
	fi
}

# parity_addresses <nslookup output>: the answer addresses, one per line
# (not the server's address, which has a port).
parity_addresses() {
	sed -n '/^Name:/,$p' <<<"$1" | sed -n 's/^Address:[[:space:]]*\([0-9.]*\)$/\1/p'
}

# parity_run <node>: runs all cases on the node and writes "<case>\t<result>"
# lines to $OUT/parity-<node>.tsv.
parity_run() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" ip np nodeip out names
	: >"$res"
	ip="$(parity_get "get svc -n $ns web -o jsonpath={.spec.clusterIP}")"
	np="$(parity_get "get svc -n $ns web-np -o jsonpath={.spec.ports[0].nodePort}")"
	nodeip="$(parity_get "get node $node -o wide --no-headers" | awk '{print $6}')"
	echo "$node: ClusterIP $ip, NodePort $np, node IP $nodeip" >>"$OUT/$step.txt"

	out="$(parity_exec "$node" "wget -qO- -T 5 http://$ip")"
	printf 'svc-ip\t%s\n' "$(parity_backend "$out")" >>"$res"
	out="$(parity_exec "$node" "wget -qO- -T 5 http://web")"
	printf 'svc-name\t%s\n' "$(parity_backend "$out")" >>"$res"
	out="$(parity_exec "$node" "wget -qO- -T 5 http://web.$ns.svc.cluster.local")"
	printf 'svc-fqdn\t%s\n' "$(parity_backend "$out")" >>"$res"
	out="$(parity_exec "$node" "wget -qO- -T 5 http://$nodeip:$np")"
	printf 'nodeport\t%s\n' "$(parity_backend "$out")" >>"$res"

	out="$(parity_exec "$node" "nslookup web-hl.$ns.svc.cluster.local")"
	printf 'headless\t%s pod IPs\n' "$(parity_addresses "$out" | grep -c .)" >>"$res"

	# One connection per request: busybox wget does not keep it open.
	out="$(parity_exec "$node" "for i in \$(seq 40); do wget -qO- -T 5 http://$ip || echo failed; done")"
	# shellcheck disable=SC2046 # one word per answer
	names=$(grep -E '^(web-|failed)' <<<"$out")
	# shellcheck disable=SC2086 # one word per answer
	printf 'endpoints\t%s\n' "$(parity_order $names)" >>"$res"

	out="$(parity_exec "$node" "nslookup web.$ns.svc.cluster.local")"
	if [ -n "$ip" ] && [ "$(parity_addresses "$out")" = "$ip" ]; then
		printf 'dns-a\tClusterIP\n' >>"$res"
	else
		printf 'dns-a\t%s\n' "$(parity_addresses "$out" | tr '\n' ' ' | sed 's/ $//;s/^$/no address/')" >>"$res"
	fi
	out="$(parity_exec "$node" "nslookup -type=srv _http._tcp.web.$ns.svc.cluster.local")"
	if grep -Eq "[[:space:]]80[[:space:]]+web\.$ns\.svc\.cluster\.local" <<<"$out"; then
		printf 'dns-srv\tport 80\n' >>"$res"
	else
		printf 'dns-srv\t%s\n' "$(grep -Ev '^(Server|Address:.*:53|$)' <<<"$out" | head -1 | cut -c1-60)" >>"$res"
	fi
	out="$(parity_exec "$node" "cat /etc/resolv.conf")"
	# The first three: the kubelet of a Docker node appends the search
	# domains of its host (on GitHub runners *.cloudapp.net).
	printf 'dns-search\t%s\n' "$(sed -n 's/^search[[:space:]]*//p' <<<"$out" | awk '{ print $1, $2, $3 }' | sed "s/\b$ns\b/<ns>/g")" >>"$res"
	out="$(parity_exec "$node" "wget -qO- -T 5 http://web.$ns")"
	printf 'dns-partial\t%s\n' "$(parity_backend "$out")" >>"$res"
	out="$(parity_exec "$node" "nslookup web.$ns")"
	if [ -n "$ip" ] && [ "$(parity_addresses "$out")" = "$ip" ]; then
		printf 'nslookup-dots\tClusterIP\n' >>"$res"
	elif grep -q NXDOMAIN <<<"$out"; then
		printf 'nslookup-dots\tNXDOMAIN\n' >>"$res"
	else
		printf 'nslookup-dots\t%s\n' "$(parity_addresses "$out" | tr '\n' ' ' | sed 's/ $//;s/^$/no address/')" >>"$res"
	fi
	out="$(parity_exec "$node" "nslookup nope.$ns.svc.cluster.local")"
	if grep -q NXDOMAIN <<<"$out"; then
		printf 'dns-nxdomain\tNXDOMAIN\n' >>"$res"
	else
		printf 'dns-nxdomain\t%s\n' "$(grep -Ev '^(Server|Address:.*:53|$)' <<<"$out" | head -1 | cut -c1-60)" >>"$res"
	fi
}

# parity_cross_run <node>: runs the cross-node cases on the Docker node and
# adds "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_cross_run() {
	local node=$1 res="$OUT/parity-$1.tsv" podip ip np lnp nodeip cip out
	podip="$(parity_get "get pods -n parity-tab -l app=web -o jsonpath={.items[0].status.podIP}")"
	ip="$(parity_get "get svc -n parity-tab web -o jsonpath={.spec.clusterIP}")"
	np="$(parity_get "get svc -n parity-tab web-np -o jsonpath={.spec.ports[0].nodePort}")"
	nodeip="$(parity_get "get node $node -o wide --no-headers" | awk '{print $6}')"
	cip="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$N" 2>/dev/null)"
	echo "$node, cross: tab pod $podip, tab ClusterIP $ip, tab NodePort $np, node IP $nodeip, container $N $cip" >>"$OUT/$step.txt"

	out="$(parity_exec "$node" "wget -qO- -T 5 http://$ip")"
	printf 'cross-svc\t%s\n' "$(parity_backend "$out")" >>"$res"
	out="$(parity_exec "$node" "wget -qO- -T 5 http://$nodeip:$np")"
	printf 'cross-nodeport-pod\t%s\n' "$(parity_backend "$out")" >>"$res"
	out="$(parity_exec "$node" "wget -qO- -T 5 http://$podip:8080" hostclient)"
	printf 'host-pod\t%s\n' "$(parity_backend "$out")" >>"$res"
	out="$(parity_exec "$node" "wget -qO- -T 5 http://127.0.0.1:$np" hostclient)"
	printf 'host-nodeport-lo\t%s\n' "$(parity_backend "$out")" >>"$res"
	# Guard: the NodePort of the node's own Service. Without
	# CAP_SYS_ADMIN (the flags of join, as in CI) the agent runs the pods
	# in network namespaces of its own (node/agent/userns.go), and the
	# container IP does not serve node ports at all.
	lnp="$(parity_get "get svc -n parity-$node web-np -o jsonpath={.spec.ports[0].nodePort}")"
	if [ -n "$cip" ] && out="$(curl -sS -m 8 "http://$cip:$lnp" 2>&1)" && [ "$(parity_backend "$out")" = "web pod" ]; then
		out="$(curl -sS -m 8 "http://$cip:$np" 2>&1)"
		printf '$ [docker host] curl -m 8 http://%s:%s\n%s\n' "$cip" "$np" "$out" >>"$OUT/$step.txt"
		printf 'ext-nodeport\t%s\n' "$(parity_backend "$out")" >>"$res"
	elif [ -n "$cip" ]; then
		printf '$ [docker host] curl -m 8 http://%s:%s (the node'"'"'s own NodePort)\n%s\n' "$cip" "$lnp" "$out" >>"$OUT/$step.txt"
		printf 'ext-nodeport\tn/a\n' >>"$res"
	else
		# No container of this name, or no IP of its own (host network).
		printf 'ext-nodeport\tn/a\n' >>"$res"
	fi
}

# parity_setup <node>: creates the objects of the node and waits for them.
# Only a Docker node gets the part after "Docker node only" in parity.yaml.
parity_setup() {
	local f
	f="$(sed "s/\bNODE\b/$1/g;s/\bNS\b/parity-$1/g" "$here/parity.yaml")"
	if [ "$(parity_kind "$1")" != docker ]; then
		f="$(sed '/^# ---- Docker node only/,$d' <<<"$f")"
	fi
	run tab run "kubectl delete namespace parity-$1 --ignore-not-found --wait=true"
	run tab run "kubectl apply -f - <<'EOF'
$f
EOF"
	wait_for "kubectl get pods -n parity-$1 --no-headers" '^client +1/1 +Running' 180 &&
		wait_for "kubectl get deploy -n parity-$1 web --no-headers" '^web +2/2 ' 180 || return 1
	if [ "$(parity_kind "$1")" = docker ]; then
		wait_for "kubectl get pods -n parity-$1 --no-headers" '^hostclient +1/1 +Running' 180
	fi
}

# parity_cleanup <started worker or ""> <nodes...>: deletes the namespaces
# and the worker node that the step started: the next join numbers the
# Docker node after the workers (node-2), and the other steps want node-1.
parity_cleanup() {
	local started=$1 node
	shift
	for node in "$@"; do
		run tab run "kubectl delete namespace parity-$node --ignore-not-found --wait=false"
	done
	[ -z "$started" ] || run tab run "rmnode --force $started"
}

step_parity() {
	local nodes=() node c name what want got cell cells kind ok all line started="" cross=() hastab=0
	if [ -n "${PARITY_NODES:-}" ]; then
		read -ra nodes <<<"$PARITY_NODES"
	else
		# A worker node: the first one there, or a new one.
		node="$(tab run 'kubectl get nodes --no-headers' 2>/dev/null | tr -d '\r' | awk '$1 ~ /^tab-worker-/ { print $1; exit }')"
		if [ -z "$node" ]; then
			node="$(tab run addnode 2>&1 | tr -d '\r' | tee -a "$OUT/$step.txt" | sed -n 's/^\(tab-worker-[0-9]*\) .*/\1/p' | head -1)"
			started=$node
		fi
		nodes=(tab "${node:-tab-worker-1}")
		# The first Ready node that is not in the browser: the Docker node.
		node="$(tab run 'kubectl get nodes --no-headers' 2>/dev/null | tr -d '\r' | awk '$2 == "Ready" && $1 != "tab" && $1 !~ /^tab-worker-/ { print $1; exit }')"
		[ -z "$node" ] || nodes+=("$node")
	fi
	for node in "${nodes[@]}"; do
		if ! wait_for "kubectl get node $node --no-headers" ' Ready ' 120; then
			result FAIL "node $node is not Ready"
			parity_cleanup "$started" "${nodes[@]}"
			return 1
		fi
	done
	for node in "${nodes[@]}"; do
		if ! parity_setup "$node"; then
			k get pods -n "parity-$node" -o wide
			k describe pods -n "parity-$node"
			result FAIL "the objects on $node did not start"
			parity_cleanup "$started" "${nodes[@]}"
			return 1
		fi
	done
	for node in "${nodes[@]}"; do
		parity_run "$node"
	done
	# The cross-node cases: Docker nodes, with tab in the list.
	for node in "${nodes[@]}"; do
		[ "$node" != tab ] || hastab=1
	done
	for node in "${nodes[@]}"; do
		if [ $hastab = 1 ] && [ "$(parity_kind "$node")" = docker ]; then
			parity_cross_run "$node"
			cross=("${PARITY_CROSS_CASES[@]}")
		fi
	done

	# The table: a row per case, a column per node.
	{
		printf '| Case | Expected |'
		printf ' %s |' "${nodes[@]}"
		echo
		printf '| --- | --- |'
		printf ' --- |%.0s' "${nodes[@]}"
		echo
	} >"$OUT/parity.md"
	all=0
	for c in "${PARITY_CASES[@]}" "${cross[@]}"; do
		IFS='|' read -r name what want <<<"$c"
		line="| $name: $what | $want |" cells=""
		ok=1
		for node in "${nodes[@]}"; do
			got="$(awk -F'\t' -v c="$name" '$1 == c { print $2 }' "$OUT/parity-$node.tsv")"
			kind="$(parity_kind "$node")"
			if [ -z "$got" ] && [ "$kind" != docker ] && [[ " ${PARITY_CROSS_CASES[*]} " == *" $c "* ]]; then
				cell="n/a"
			elif [ "$got" = "n/a" ]; then
				cell="n/a"
			elif [ "$got" = "$want" ]; then
				cell="ok"
			elif [ -n "${PARITY_KNOWN["$name:$kind"]:-}" ] && [ "$got" = "${PARITY_KNOWN["$name:$kind"]%%|*}" ]; then
				cell="known: $got (${PARITY_KNOWN["$name:$kind"]#*|})"
			else
				cell="**$got**"
				ok=0
			fi
			line="$line $cell |" cells="$cells $cell |"
		done
		echo "$line" >>"$OUT/parity.md"
		if [ $ok = 1 ]; then
			result PASS "$name: $what"
		else
			result FAIL "$name: $what:$cells"
			all=1
		fi
	done
	if [ ${#cross[@]} = 0 ]; then
		result SKIP "cross-node cases: they need tab and a Docker node"
	fi
	cat "$OUT/parity.md" >>"$OUT/$step.txt"
	parity_cleanup "$started" "${nodes[@]}"
	return $all
}
