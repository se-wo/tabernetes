#!/bin/bash
# shellcheck disable=SC2154 # step, OUT and N come from check.sh
# parity-tp.sh: the set tp of the step parity. parity.sh sources it; the
# objects are in parity-tp.yaml. Traffic policies. In the namespace of each
# node, web-away runs on the next node in the list (AWAY), so every column
# has the same layout and the same expected result:
#
#   itp-local       20 requests to itp (internalTrafficPolicy Local; the two
#                   web pods of the node and web-away) reach the web pods
#                   of the node only
#   itp-none        itp-away (internalTrafficPolicy Local, web-away only):
#                   kube-proxy drops (the rule "has no local endpoints"), so
#                   the client times out; it rejects only a Service without
#                   any endpoint
#   host-itp-none   ... the same from hostclient-tp, a hostNetwork pod; on
#                   tab and the worker node the host path (the terminal of
#                   the tab takes it too)
#   etp-pod         etp-away (NodePort, externalTrafficPolicy Local,
#                   web-away only) on the client's node IP: kube-proxy gives
#                   pod traffic the Cluster policy, so web-away answers
#   host-etp-lo     ... from hostclient-tp to 127.0.0.1:<NodePort>: traffic
#                   of the host (src-type LOCAL) gets the Cluster policy too
#
# Docker node only, from the Docker host, with the guard of ext-nodeport
# (the container IP must serve the node's own NodePort; in CI it does not,
# so they are n/a there). The other columns are n/a.
#
#   ext-etp-remote  the Docker host to <container IP>:<etp-away NodePort>:
#                   traffic from outside the cluster, no local endpoint, so
#                   kube-proxy drops: timeout
#   ext-etp-local   ... to the NodePort of etp-here (externalTrafficPolicy
#                   Local, the web pods of the node): web pod
#
# The tab and the worker node have no client outside the cluster: every pod
# is in the ClusterCIDR and the rest is the host of the node, which both get
# the Cluster policy, and no Docker host reaches their node IP. So
# externalTrafficPolicy cannot make a difference there (README.md).
#
# The set needs two nodes; with one, AWAY is the node itself and every case
# is n/a. web-away has a name that starts with web- (parity_outcome), but
# never the label app=web: the cases headless and endpoints of the set base
# count the pods with app=web.

# shellcheck disable=SC2034 # step_parity reads PARITY_CASES_<set>
PARITY_CASES_tp=(
	"itp-local|internalTrafficPolicy Local, 2 endpoints here and 1 away, 20 requests|local only, 20/20"
	"itp-none|internalTrafficPolicy Local, the only endpoint away|timeout"
	"host-itp-none|hostNetwork pod, internalTrafficPolicy Local, the only endpoint away|timeout"
	"etp-pod|pod to <node IP>:<NodePort>, externalTrafficPolicy Local, the only endpoint away|web pod"
	"host-etp-lo|hostNetwork pod to 127.0.0.1:<the same NodePort>|web pod"
	"ext-etp-remote|Docker host to <container IP>:<the same NodePort>|timeout"
	"ext-etp-local|Docker host to <container IP>:<NodePort>, externalTrafficPolicy Local, endpoints here|web pod"
)

# parity_tp_one <output of parity_req>: the outcome of one request.
parity_tp_one() {
	local got=()
	mapfile -t got < <(parity_outcomes "$1")
	if [ ${#got[@]} = 1 ]; then
		case "${got[0]}" in
		web-*) echo "web pod" ;;
		*) echo "${got[0]}" ;;
		esac
	else
		echo "${#got[@]} of 1 requests: $(head -1 <<<"$1" | cut -c1-60)"
	fi
}

# parity_tp_local <outcomes...>: "local only, N/N" when every request got an
# answer of a web pod other than web-away, else the count of each outcome.
parity_tp_local() {
	local o here=0
	for o in "$@"; do
		case "$o" in
		web-away*) ;;
		web-*) here=$((here + 1)) ;;
		esac
	done
	if [ $# -gt 0 ] && [ $here = $# ]; then
		echo "local only, $#/$#"
	else
		printf '%s\n' "$@" | sed 's/^web-away.*/web-away/;s/^web-.*/local/' | grep . | sort | uniq -c |
			awk '{ c = $1; $1 = ""; printf "%s%s %s", sep, substr($0, 2), c; sep = ", " } END { print (sep == "" ? "no answer" : "") }'
	fi
}

# parity_tp_ext <case> <url> <tsv>: the Docker host requests the URL with
# curl and adds the outcome of the case.
parity_tp_ext() {
	local out rc s=$SECONDS
	out="$(curl -sS -m "$PARITY_T" "$2" 2>&1)"
	rc=$?
	printf '$ [docker host] curl -m %s %s\n%s\n' "$PARITY_T" "$2" "$out" >>"$OUT/$step.txt"
	printf '%s\t%s\n' "$1" "$(parity_outcome "$out" "$rc" $((SECONDS - s)))" >>"$3"
}

# parity_set_tp <node>: runs the cases of the set tp on the node and adds
# "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_set_tp() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" away ip awayip np herenp lnp nodeip cip n out got=() c
	away="$(parity_away "$node")"
	if [ "$away" = "$node" ]; then
		for c in "${PARITY_CASES_tp[@]}"; do
			printf '%s\tn/a\n' "${c%%|*}" >>"$res"
		done
		echo "$node, set tp: n/a, it needs a second node" >>"$OUT/$step.txt"
		return
	fi
	ip="$(parity_get "get svc -n $ns itp -o jsonpath={.spec.clusterIP}")"
	awayip="$(parity_get "get svc -n $ns itp-away -o jsonpath={.spec.clusterIP}")"
	np="$(parity_get "get svc -n $ns etp-away -o jsonpath={.spec.ports[0].nodePort}")"
	nodeip="$(parity_get "get node $node -o wide --no-headers" | awk '{print $6}')"
	echo "$node, set tp: web-away on $away, itp ClusterIP $ip, itp-away ClusterIP $awayip, etp-away NodePort $np, node IP $nodeip" >>"$OUT/$step.txt"

	# The barriers: the local web pods behind itp, web-away behind etp-away
	# (from the pod and from the host), and itp-away: first web-away ready
	# in its EndpointSlice, then requests until it no longer refuses (no
	# endpoint seen yet gives a REJECT). itp and itp-away come from one
	# apply and itp answers, so a timeout here is the drop, not a Service
	# that kube-proxy has not programmed yet.
	parity_barrier "$node" "http://$ip" answer "http://$nodeip:$np" answer >/dev/null
	PARITY_POD=hostclient-tp parity_barrier "$node" "http://127.0.0.1:$np" answer >/dev/null
	n=0
	for _ in $(seq 20); do
		n="$(parity_get "get endpointslice -n $ns -l kubernetes.io/service-name=itp-away -o jsonpath='{range .items[*].endpoints[?(@.conditions.ready==true)]}{.addresses[0]}{\" \"}{end}'" | wc -w)"
		[ "$n" = 1 ] && break
		sleep 1
	done
	echo "barrier itp-away: $n ready endpoint(s) in its EndpointSlice" >>"$OUT/$step.txt"
	# shellcheck disable=SC2016 # for the shell in the pod
	parity_exec "$node" 's=$(date +%s); while [ $(($(date +%s) - s)) -lt 20 ]; do o=$(wget -qO- -T '"$PARITY_BARRIER_T"' http://'"$awayip"' 2>&1); case "$o" in *refused*) sleep 1 ;; *) break ;; esac; done; echo "barrier itp-away: not refused after $(($(date +%s) - s)) s: $o"' >/dev/null

	# Without web-away in the EndpointSlice of itp, itp-local would pass
	# without testing anything.
	n="$(parity_get "get endpointslice -n $ns -l kubernetes.io/service-name=itp -o jsonpath='{range .items[*].endpoints[?(@.conditions.ready==true)]}{.addresses[0]}{\" \"}{end}'" | wc -w)"
	if [ "$n" != 3 ]; then
		printf 'itp-local\t%s ready endpoint(s), not 3\n' "$n" >>"$res"
	else
		out="$(parity_exec "$node" "$(parity_req "http://$ip" 20)")"
		mapfile -t got < <(parity_outcomes "$out")
		printf 'itp-local\t%s\n' "$(parity_tp_local "${got[@]}")" >>"$res"
	fi
	out="$(parity_exec "$node" "$(parity_req "http://$awayip")")"
	printf 'itp-none\t%s\n' "$(parity_tp_one "$out")" >>"$res"
	out="$(parity_exec "$node" "$(parity_req "http://$awayip")" hostclient-tp)"
	printf 'host-itp-none\t%s\n' "$(parity_tp_one "$out")" >>"$res"
	out="$(parity_exec "$node" "$(parity_req "http://$nodeip:$np")")"
	printf 'etp-pod\t%s\n' "$(parity_tp_one "$out")" >>"$res"
	out="$(parity_exec "$node" "$(parity_req "http://127.0.0.1:$np")" hostclient-tp)"
	printf 'host-etp-lo\t%s\n' "$(parity_tp_one "$out")" >>"$res"

	if [ "$(parity_kind "$node")" != docker ]; then
		printf 'ext-etp-remote\tn/a\next-etp-local\tn/a\n' >>"$res"
		return
	fi
	# The guard of ext-nodeport (parity_cross_run): the container IP must
	# serve the node's own NodePort.
	cip="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$N" 2>/dev/null)"
	lnp="$(parity_get "get svc -n $ns web-np -o jsonpath={.spec.ports[0].nodePort}")"
	herenp="$(parity_get "get svc -n $ns etp-here -o jsonpath={.spec.ports[0].nodePort}")"
	if [ -z "$cip" ] || ! out="$(curl -sS -m 8 "http://$cip:$lnp" 2>&1)" || [ "$(parity_backend "$out")" != "web pod" ]; then
		printf '$ [docker host] curl -m 8 http://%s:%s (the node'"'"'s own NodePort)\n%s\n' "${cip:-<no container IP>}" "$lnp" "${out:-}" >>"$OUT/$step.txt"
		printf 'ext-etp-remote\tn/a\next-etp-local\tn/a\n' >>"$res"
		return
	fi
	# etp-here: its rules are in place when a pod reaches it.
	parity_barrier "$node" "http://$nodeip:$herenp" answer >/dev/null
	parity_tp_ext ext-etp-remote "http://$cip:$np" "$res"
	parity_tp_ext ext-etp-local "http://$cip:$herenp" "$res"
}
