#!/bin/bash
# shellcheck disable=SC2154 # here, step and OUT come from check.sh
# parity.sh: the step parity of check.sh. check.sh sources it.
#
# The parity table of issue #98 (docs/product/roadmap.md): the same manifest
# must give the same result on every node. The step runs one scenario table
# on the tab node, on a node in a Web Worker and on the Docker node, and
# compares each result with the expected one.
#
# The cases come in sets. The set base (the first slice) is in this file:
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
# Every other set <set> is a pair of files of its own, so that a new set does
# not touch this file: parity-<set>.sh with the array PARITY_CASES_<set> and
# the function parity_set_<set> <node> (see parity-svc.sh), and
# parity-<set>.yaml with its objects. Its PARITY_KNOWN entries go into
# parity-<set>.sh too. Besides NODE and NS, a parity-<set>.yaml can use AWAY:
# the next node in the list, round robin (the last one gets the first), for
# objects of the namespace that run on another node (set tp).
#
# The objects are in parity.yaml (and parity-<set>.yaml for each set that
# runs), once for each node, in the namespace parity-<node>: two busybox httpd
# behind three Services and a client pod, all on that node. The step prints
# one line per case: PASS when every node gives the expected result or a
# known difference (PARITY_KNOWN below), FAIL when one does not. The table is
# in $OUT/parity.md. A Docker node also gets hostclient, a hostNetwork pod.
#
# Env:
#   PARITY_NODES  the nodes (default: tab, a worker node, and the Docker node
#                 when one is joined). Without a worker node the step starts
#                 one with addnode, and removes it at the end.
#   PARITY_SETS   the sets that run, separated by spaces or commas (default:
#                 all). Only their objects are created.

# The cases of the set base in order: name|what|expected result.
# shellcheck disable=SC2034 # step_parity reads PARITY_CASES_<set>
PARITY_CASES_base=(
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

# parity_away <node>: the node after it in PARITY_NODE_LIST (step_parity
# sets it), round robin; the node itself when it is the only one.
parity_away() {
	local i n=${#PARITY_NODE_LIST[@]}
	for ((i = 0; i < n; i++)); do
		if [ "${PARITY_NODE_LIST[i]}" = "$1" ]; then
			echo "${PARITY_NODE_LIST[(i + 1) % n]}"
			return
		fi
	done
	echo "$1"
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
# The cases of the set base use it; the other sets use parity_outcome.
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
	if [ $i = 0 ]; then
		echo "no answer"
	elif [ $bad -gt 0 ]; then
		echo "$bad of $i failed"
	elif [ ${#seen[@]} -lt 2 ]; then
		echo "one endpoint, $i/$i"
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

# PARITY_T: the wget timeout of parity_req, in seconds. 3 s is enough to
# tell a drop (timeout) from a reject (refused).
PARITY_T=3
# PARITY_BARRIER_T: the wget timeout of parity_barrier, in seconds. Shorter:
# the barrier only waits, it does not tell outcomes apart.
PARITY_BARRIER_T=2

# parity_req '<url>' [count]: the shell command line for parity_exec that
# requests the URL count times (default 1), one connection each, and prints
# "rc=<exit code> t=<seconds>" after each request.
parity_req() {
	# shellcheck disable=SC2016 # for the shell in the pod
	printf 'for i in $(seq %s); do s=$(date +%%s); wget -qO- -T %s %s 2>&1; echo "rc=$? t=$(($(date +%%s) - s))"; done' "${2:-1}" "$PARITY_T" "$1"
}

# parity_outcome '<output>' <exit code> <seconds>: the outcome of one
# request: "web pod" (the answer of a pod whose name starts with web-),
# refused, timeout, reset, "bad address" (the name did not resolve), or "no
# answer: <first line>". The error text of wget decides (busybox and the tab
# print the same texts); the time only when there is none. "bad address"
# comes before the time: a resolver that gets no answer takes seconds too.
parity_outcome() {
	local first
	if grep -q '^web-' <<<"$1"; then
		echo "web pod"
	elif grep -qi 'connection refused' <<<"$1"; then
		echo refused
	elif grep -qi 'timed out' <<<"$1"; then
		echo timeout
	elif grep -qi 'connection reset' <<<"$1"; then
		echo reset
	elif grep -qi 'bad address' <<<"$1"; then
		echo "bad address"
	elif [ "$2" != 0 ] && [ "${3:-0}" -ge $((PARITY_T - 1)) ]; then
		echo timeout
	else
		first="$(grep -m1 . <<<"$1" | cut -c1-60)"
		echo "no answer: ${first:-exit code $2}"
	fi
}

# parity_outcomes '<output of parity_req>': one line per request: the name
# of the web pod that answered, or the outcome (parity_outcome).
parity_outcomes() {
	local line chunk="" o
	while IFS= read -r line; do
		if [[ $line =~ ^rc=([0-9]+)\ t=([0-9]+)$ ]]; then
			o="$(parity_outcome "$chunk" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}")"
			[ "$o" != "web pod" ] || o="$(grep -m1 '^web-' <<<"$chunk")"
			echo "$o"
			chunk=""
		else
			chunk+="$line"$'\n'
		fi
	done <<<"$1"
}

# parity_mix <count> <outcomes...>: "answers and refused", "answers only"
# or "refused only"; "<n> of <N>: <outcome>" when other outcomes are there,
# and "<got> of <count> requests" when outcomes are missing (a lost rc= line,
# an exec that ended early).
parity_mix() {
	local o web=0 ref=0 other=0 first="" n=$1
	shift
	if [ $# != "$n" ]; then
		echo "$# of $n requests"
		return
	fi
	for o in "$@"; do
		case "$o" in
		web-*) web=$((web + 1)) ;;
		refused) ref=$((ref + 1)) ;;
		*) other=$((other + 1)) first=${first:-$o} ;;
		esac
	done
	if [ $# = 0 ]; then
		echo "no answer"
	elif [ $other -gt 0 ]; then
		echo "$other of $#: $first"
	elif [ $web -gt 0 ] && [ $ref -gt 0 ]; then
		echo "answers and refused"
	elif [ $web -gt 0 ]; then
		echo "answers only"
	else
		echo "refused only"
	fi
}

# parity_barrier <node> <url> <answer|refused|both> [<url> <want>...]: waits
# (at most 20 s for each URL) until requests from the client pod to the URL
# have shown an answer of a web pod, a refused connection, or both. The
# barrier is the data plane itself (kube-proxy rules, the proxy of the tab),
# not the EndpointSlice: both lag behind it. It does not decide a case: the
# case measures afterwards with requests of its own. The log has the times.
# PARITY_POD picks another pod of the node than client.
parity_barrier() {
	local node=$1 cmd="" cond
	shift
	while [ $# -ge 2 ]; do
		# shellcheck disable=SC2016 # for the shell in the pod
		case "$2" in
		answer) cond='[ $a = 1 ]' ;;
		refused) cond='[ $b = 1 ]' ;;
		*) cond='[ $a$b = 11 ]' ;;
		esac
		# shellcheck disable=SC2016 # for the shell in the pod
		cmd+='s=$(date +%s); a=0; b=0; while [ $(($(date +%s) - s)) -lt 20 ]; do o=$(wget -qO- -T '"$PARITY_BARRIER_T"' '"$1"' 2>&1); case "$o" in web-*) a=1 ;; *refused*) b=1 ;; esac; '"$cond"' && break; done; echo "barrier '"$1 $2"': answer=$a refused=$b after $(($(date +%s) - s)) s"; '
		shift 2
	done
	parity_exec "$node" "$cmd" "${PARITY_POD:-client}"
}

# parity_set_base <node>: runs the cases of the set base on the node and adds
# "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_set_base() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" ip np nodeip out names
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
	elif grep -Eq 'NXDOMAIN|SERVFAIL' <<<"$out"; then
		# <svc>.<ns> without the search path is a name in the top-level
		# domain <ns>: CoreDNS forwards it to the resolver of the node,
		# which says NXDOMAIN or, on some GitHub runners, SERVFAIL. Both
		# mean the name is not found.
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

# parity_setup <node> <sets...>: creates the objects of the node (parity.yaml
# and parity-<set>.yaml of each set) and waits until every pod is Ready.
# Only a Docker node gets the part after "Docker node only" of each file.
parity_setup() {
	local node=$1 s y f="" out end
	shift
	for s in "" "$@"; do
		y="$here/parity${s:+-$s}.yaml"
		[ "$s" != base ] && [ -e "$y" ] || continue
		y="$(sed "s/\bNODE\b/$node/g;s/\bNS\b/parity-$node/g;s/\bAWAY\b/$(parity_away "$node")/g" "$y")"
		if [ "$(parity_kind "$node")" != docker ]; then
			y="$(sed '/^# ---- Docker node only/,$d' <<<"$y")"
		fi
		f+="$y"$'\n'
	done
	# Pods of an earlier or interrupted run may still wait in a preStop hook
	# or their grace period (set term): delete them at once, so the namespace
	# goes away within the timeout of one tab command.
	run tab run "kubectl -n parity-$node delete pod --all --grace-period=0 --force --ignore-not-found --wait=false"
	run tab run "kubectl delete namespace parity-$node --ignore-not-found --wait=true"
	run tab run "kubectl apply -f - <<'EOF'
$f
EOF"
	wait_for "kubectl get pods -n parity-$node --no-headers" '^client +1/1 +Running' 180 &&
		wait_for "kubectl get deploy -n parity-$node web --no-headers" '^web +2/2 ' 180 || return 1
	if [ "$(parity_kind "$node")" = docker ]; then
		wait_for "kubectl get pods -n parity-$node --no-headers" '^hostclient +1/1 +Running' 180 || return 1
	fi
	# Every pod of the sets: Running, all containers ready.
	end=$((SECONDS + 180))
	while ((SECONDS < end)); do
		out="$(tab run "kubectl get pods -n parity-$node --no-headers" 2>&1 | tr -d '\r')"
		if grep -q . <<<"$out" && awk '{ split($2, r, "/"); if (r[1] != r[2] || $3 != "Running") bad = 1 } END { exit bad }' <<<"$out"; then
			break
		fi
		sleep 5
	done
	printf '$ kubectl get pods -n parity-%s\n%s\n' "$node" "$out" >>"$OUT/$step.txt"
	((SECONDS < end)) || return 1
	# The cases headless and endpoints count the pods with app=web: a set
	# must not add one.
	out="$(tab run "kubectl get pods -n parity-$node -l app=web --no-headers" 2>/dev/null | tr -d '\r' | grep -c .)"
	if [ "$out" != 2 ]; then
		echo "parity-$node has $out pods with app=web, not 2" >>"$OUT/$step.txt"
		return 1
	fi
}

# parity_run <node> <sets...>: runs the cases of the sets on the node. Each
# set writes "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_run() {
	local node=$1 s
	shift
	: >"$OUT/parity-$node.tsv"
	for s in "$@"; do
		"parity_set_$s" "$node"
	done
}

# parity_cleanup <started worker or ""> <nodes...>: deletes the namespaces
# and the worker node that the step started: the next join numbers the
# Docker node after the workers (node-2), and the other steps want node-1.
parity_cleanup() {
	local started=$1 node
	shift
	for node in "$@"; do
		run tab run "kubectl -n parity-$node delete pod --all --grace-period=0 --force --ignore-not-found --wait=false"
		run tab run "kubectl delete namespace parity-$node --ignore-not-found --wait=false"
	done
	[ -z "$started" ] || run tab run "rmnode --force $started"
}

step_parity() {
	local nodes=() node c name what want got cell cells kind ok measured all line started="" cross=() hastab=0 sets=() list=() s cases=() ref
	IFS=', ' read -ra list <<<"${PARITY_SETS:-${PARITY_ALL_SETS[*]}}"
	for s in "${list[@]}"; do
		if [[ " ${PARITY_ALL_SETS[*]} " != *" $s "* ]]; then
			result FAIL "unknown set $s in PARITY_SETS (sets: ${PARITY_ALL_SETS[*]})"
			return 1
		fi
		# Each set once, also for PARITY_SETS=base,base.
		[[ " ${sets[*]} " == *" $s "* ]] || sets+=("$s")
	done
	for s in "${sets[@]}"; do
		ref="PARITY_CASES_${s}[@]"
		cases+=("${!ref}")
	done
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
	PARITY_NODE_LIST=("${nodes[@]}")
	for node in "${nodes[@]}"; do
		if ! parity_setup "$node" "${sets[@]}"; then
			k get pods -n "parity-$node" -o wide
			k describe pods -n "parity-$node"
			result FAIL "the objects on $node did not start"
			parity_cleanup "$started" "${nodes[@]}"
			return 1
		fi
	done
	for node in "${nodes[@]}"; do
		parity_run "$node" "${sets[@]}"
	done
	# The cross-node cases (set base): Docker nodes, with tab in the list.
	for node in "${nodes[@]}"; do
		[ "$node" != tab ] || hastab=1
	done
	for node in "${nodes[@]}"; do
		if [ $hastab = 1 ] && [[ " ${sets[*]} " == *" base "* ]] && [ "$(parity_kind "$node")" = docker ]; then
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
	for c in "${cases[@]}" "${cross[@]}"; do
		IFS='|' read -r name what want <<<"$c"
		line="| $name: $what | $want |" cells=""
		ok=1 measured=0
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
			[ "$cell" = "n/a" ] || measured=1
			line="$line $cell |" cells="$cells $cell |"
		done
		echo "$line" >>"$OUT/parity.md"
		if [ $measured = 0 ]; then
			# Nothing measured is not a PASS.
			result SKIP "$name: $what: n/a on every node"
		elif [ $ok = 1 ]; then
			result PASS "$name: $what"
		else
			result FAIL "$name: $what:$cells"
			all=1
		fi
	done
	if [ ${#cross[@]} = 0 ] && [[ " ${sets[*]} " == *" base "* ]]; then
		result SKIP "cross-node cases: they need tab and a Docker node"
	fi
	cat "$OUT/parity.md" >>"$OUT/$step.txt"
	parity_cleanup "$started" "${nodes[@]}"
	return $all
}

# The other sets: parity-<set>.sh next to this file, in the order of their
# file names after base.
PARITY_ALL_SETS=(base)
for parity_f in "$here"/parity-*.sh; do
	[ -e "$parity_f" ] || continue
	parity_s=${parity_f##*/parity-}
	parity_s=${parity_s%.sh}
	# The set name is part of variable and function names.
	if [[ ! $parity_s =~ ^[a-z0-9_]+$ ]]; then
		echo "parity.sh: ignored $parity_f: a set name has only a-z, 0-9 and _" >&2
		continue
	fi
	# shellcheck source=/dev/null
	. "$parity_f"
	PARITY_ALL_SETS+=("$parity_s")
done
unset parity_f parity_s
