#!/bin/bash
# shellcheck disable=SC2154 # step and OUT come from check.sh
# parity-np.sh: the set np of the step parity. parity.sh sources it; the pods
# are in parity-np.yaml. NetworkPolicy, with the expected results of upstream
# Kubernetes (a denied connection is dropped, so wget times out):
#
#   np-deny         a policy that selects the web pods with no ingress rule:
#                   np-client to a web pod IP times out
#   np-deny-svc     ... to the Service web: the policy sees the pod behind
#                   the ClusterIP (after the DNAT), so it times out too
#   np-ns           an added policy allows ingress from the namespace of the
#                   pods (namespaceSelector kubernetes.io/metadata.name):
#                   other to the Service web answers, next to np-deny
#   np-allow-label  only a policy that allows ingress from role=client on
#                   port 8080: np-client to the Service web answers
#   np-allow-other  ... other (without role=client) times out
#   np-svcport      a policy that allows role=client on port 80 only, the
#                   port of the Service: np-client to the Service web times
#                   out. A policy matches the port of the pod (targetPort).
#   np-egress-dns   a policy on np-client that allows egress only to the pods
#                   k8s-app=kube-dns in kube-system on 53/UDP and 53/TCP:
#                   nslookup of the Service web gives its ClusterIP
#   np-egress-http  ... and wget to the Service web times out
#
# Cross-node cases, in the column of the Docker node, only when tab is in the
# list too (the other columns are n/a):
#
#   np-cross-in     a deny policy on the web pods of the Docker node: np-client
#                   of tab to such a pod IP times out. The engine of the tab
#                   already decides it at the dial: it evaluates the egress of
#                   the source and the ingress of the destination in one call,
#                   also for a pod of another node.
#   np-cross-out    a deny policy on the web pods of tab: np-client of the
#                   Docker node to such a pod IP times out (the engine of the
#                   tab decides, the connection comes through the podlink)
#
# Neither cross-node case needs kube-network-policies on the Docker node.
#
# The policies come one after the other, and each step waits on the data
# plane: requests until the connection that the policy changes shows its new
# outcome (at most 20 s; the log and a facts line have the time). Only then
# the cases measure. A barrier that does not end does not stop the cases:
# they measure anyway, and fail with what they see.
#
# The Docker node enforces NetworkPolicy with kube-network-policies through
# nfqueue with "queue bypass": until the daemon binds its queue, or while it
# restarts, every packet passes. So the cases of the Docker node that need it
# (all but the cross-node ones) run only after the step netpol has printed
# "PASS netpol: deny" into $OUT/summary.txt (the workflow runs this set in a
# step of its own after the step NetworkPolicy), and only if the pod of
# kube-network-policies on the node did not restart during the set.
# Otherwise they are n/a, and a SKIP line gives the reason.

# shellcheck disable=SC2034 # step_parity reads PARITY_CASES_<set>
PARITY_CASES_np=(
	"np-deny|ingress deny of the web pods, to a pod IP|timeout"
	"np-deny-svc|ingress deny of the web pods, to the Service|timeout"
	"np-ns|plus ingress from the namespace, other to the Service|web pod"
	"np-allow-label|ingress from role=client on 8080, np-client to the Service|web pod"
	"np-allow-other|ingress from role=client on 8080, other to the Service|timeout"
	"np-svcport|ingress from role=client on port 80 (the Service port)|timeout"
	"np-egress-dns|egress only to kube-dns 53, nslookup of the Service|ClusterIP"
	"np-egress-http|egress only to kube-dns 53, wget to the Service|timeout"
	"np-cross-in|tab pod to a Docker pod IP behind a deny policy|timeout"
	"np-cross-out|Docker pod to a tab pod IP behind a deny policy|timeout"
)

# np_apply <ns> <name> '<spec lines>': applies the NetworkPolicy <name>.
np_apply() {
	run tab run "kubectl apply -f - <<'EOF'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: $2, namespace: $1}
spec:
$3
EOF"
}

# np_delete <ns> <names...>: deletes NetworkPolicies.
np_delete() {
	local ns=$1
	shift
	run tab run "kubectl delete networkpolicy -n $ns $* --ignore-not-found"
}

# np_wait <node> <pod> <url> <answer|timeout> <what>: requests the URL from
# the pod of the node every second, for at most 20 s, until it shows the
# outcome, and records the time as a fact. Returns 1 when it did not.
np_wait() {
	local node=$1 pod=$2 url=$3 want=$4 out
	# shellcheck disable=SC2016 # for the shell in the pod
	out="$(parity_exec "$node" 's=$(date +%s); g=none; while [ $(($(date +%s) - s)) -lt 20 ]; do a=$(date +%s); o=$(wget -qO- -T 2 '"$url"' 2>&1); e=$(($(date +%s) - a)); case "$o" in web-*) g=answer ;; *refused*) g=refused ;; *"timed out"*) g=timeout ;; *) if [ $e -ge 2 ]; then g=timeout; else g=other; fi ;; esac; [ "$g" = '"$want"' ] && break; [ $e -ge 1 ] || sleep 1; done; echo "barrier: $g after $(($(date +%s) - s)) s"' "$pod")"
	out="$(sed -n 's/^barrier: //p' <<<"$out" | tail -1)"
	echo "facts: np $node, $5: $pod to $url: ${out:-no barrier line} (want $want)" >>"$OUT/$step.txt"
	[[ $out == "$want after "* ]]
}

# np_one <node> <pod> <url>: the outcome of one request (parity_outcome),
# "web pod" for an answer of a web pod.
np_one() {
	local out got=()
	out="$(parity_exec "$1" "$(parity_req "$3")" "$2")"
	mapfile -t got < <(parity_outcomes "$out")
	if [ ${#got[@]} != 1 ]; then
		echo "${#got[@]} of 1 requests: $(head -1 <<<"$out" | cut -c1-60)"
	elif [[ ${got[0]} == web-* ]]; then
		echo "web pod"
	else
		echo "${got[0]}"
	fi
}

# np_engine <node>: the restart count of the pod of kube-network-policies on
# the node, or "none".
np_engine() {
	local r
	r="$(parity_get "get pods -n kube-system -l app=kube-network-policies --field-selector spec.nodeName=$1 -o jsonpath={.items[0].status.containerStatuses[0].restartCount}")"
	[[ $r =~ ^[0-9]+$ ]] && echo "$r" || echo none
}

# np_na <res> <cases...>: n/a for the cases.
np_na() {
	local res=$1 c
	shift
	for c in "$@"; do
		printf '%s\tn/a\n' "$c" >>"$res"
	done
}

# The policies of the set, as spec lines for np_apply.
NP_DENY='  podSelector: {matchLabels: {app: web}}
  policyTypes: [Ingress]'
NP_ALLOW_LABEL='  podSelector: {matchLabels: {app: web}}
  policyTypes: [Ingress]
  ingress:
    - from: [{podSelector: {matchLabels: {role: client}}}]
      ports: [{protocol: TCP, port: 8080}]'
NP_SVCPORT='  podSelector: {matchLabels: {app: web}}
  policyTypes: [Ingress]
  ingress:
    - from: [{podSelector: {matchLabels: {role: client}}}]
      ports: [{protocol: TCP, port: 80}]'
NP_EGRESS='  podSelector: {matchLabels: {role: client}}
  policyTypes: [Egress]
  egress:
    - to:
        - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}
          podSelector: {matchLabels: {k8s-app: kube-dns}}
      ports: [{protocol: UDP, port: 53}, {protocol: TCP, port: 53}]'

# parity_set_np <node>: runs the cases of the set np on the node and adds
# "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_set_np() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" kind podip ip out r0 r1 why="" tmp
	kind="$(parity_kind "$node")"
	if [ "$kind" != docker ]; then
		np_na "$res" np-cross-in np-cross-out
	fi
	if [ "$kind" = docker ]; then
		r0="$(np_engine "$node")"
		if ! grep -q '^PASS netpol: deny' "$OUT/summary.txt" 2>/dev/null; then
			why="the step netpol has not passed deny before (run it first)"
		elif [ "$r0" = none ]; then
			why="no pod of kube-network-policies on $node"
		fi
		if [ -n "$why" ]; then
			result SKIP "np on $node: $why; its cells are n/a"
			np_na "$res" np-deny np-deny-svc np-ns np-allow-label np-allow-other np-svcport np-egress-dns np-egress-http
			np_cross_in "$node"
			np_cross_out "$node"
			return
		fi
	fi
	podip="$(parity_get "get pods -n $ns -l app=web -o jsonpath={.items[0].status.podIP}")"
	ip="$(parity_get "get svc -n $ns web -o jsonpath={.spec.clusterIP}")"
	echo "$node, set np: web pod $podip, web ClusterIP $ip" >>"$OUT/$step.txt"
	# Every case below compares with a connection that works without a
	# policy, and there must be no policy left of an earlier run.
	np_delete "$ns" --all
	np_wait "$node" np-client "http://$podip:8080" answer "no policy"
	np_wait "$node" other "http://$podip:8080" answer "no policy"

	# np-deny, np-deny-svc.
	np_apply "$ns" np-deny "$NP_DENY"
	np_wait "$node" np-client "http://$podip:8080" timeout np-deny
	printf 'np-deny\t%s\n' "$(np_one "$node" np-client "http://$podip:8080")" >>"$res"
	printf 'np-deny-svc\t%s\n' "$(np_one "$node" np-client http://web)" >>"$res"
	# np-ns: policies add up, so the namespace may connect next to np-deny.
	np_apply "$ns" np-ns "  podSelector: {matchLabels: {app: web}}
  policyTypes: [Ingress]
  ingress:
    - from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: $ns}}}]"
	np_wait "$node" other "http://$podip:8080" answer np-ns
	printf 'np-ns\t%s\n' "$(np_one "$node" other http://web)" >>"$res"

	# np-allow-label, np-allow-other: the allow policy alone.
	np_apply "$ns" np-allow-label "$NP_ALLOW_LABEL"
	np_delete "$ns" np-deny np-ns
	np_wait "$node" other "http://$podip:8080" timeout np-allow-label
	printf 'np-allow-label\t%s\n' "$(np_one "$node" np-client http://web)" >>"$res"
	printf 'np-allow-other\t%s\n' "$(np_one "$node" other http://web)" >>"$res"

	# np-svcport: the policy of port 80 alone.
	np_apply "$ns" np-svcport "$NP_SVCPORT"
	np_delete "$ns" np-allow-label
	np_wait "$node" np-client "http://$podip:8080" timeout np-svcport
	printf 'np-svcport\t%s\n' "$(np_one "$node" np-client http://web)" >>"$res"

	# np-egress-dns, np-egress-http: the egress policy alone, so the
	# connection must work again in between.
	np_delete "$ns" np-svcport
	np_wait "$node" np-client "http://$podip:8080" answer "no policy"
	out="$(parity_get "get pods -n kube-system -l k8s-app=kube-dns -o wide --no-headers")"
	echo "kube-dns pods: $out" >>"$OUT/$step.txt"
	np_apply "$ns" np-egress "$NP_EGRESS"
	np_wait "$node" np-client "http://$podip:8080" timeout np-egress
	out="$(parity_exec "$node" "nslookup web.$ns.svc.cluster.local" np-client)"
	if [ -n "$ip" ] && [ "$(parity_addresses "$out")" = "$ip" ]; then
		printf 'np-egress-dns\tClusterIP\n' >>"$res"
	else
		tmp="$(grep -Ev '^(Server|Address:.*:53|$)' <<<"$out" | head -1 | cut -c1-60)"
		printf 'np-egress-dns\t%s\n' "${tmp:-no address}" >>"$res"
	fi
	printf 'np-egress-http\t%s\n' "$(np_one "$node" np-client http://web)" >>"$res"
	np_delete "$ns" np-egress

	if [ "$kind" = docker ]; then
		np_cross_in "$node"
		np_cross_out "$node"
		# S5 of the challenge: with "queue bypass", a restart lets packets
		# pass, which would look like a parity gap.
		r1="$(np_engine "$node")"
		if [ "$r0" != "$r1" ]; then
			result SKIP "np on $node: kube-network-policies restarted during the set ($r0 -> $r1); its cells are n/a"
			tmp="$(awk -F'\t' '$1 ~ /^np-/ && $1 !~ /^np-cross-/ { $2 = "n/a" } { print $1 "\t" $2 }' "$res")"
			printf '%s\n' "$tmp" >"$res"
		fi
	fi
}

# np_cross_tab: whether the namespace parity-tab has the pods of the set (tab
# is in the list).
np_cross_tab() {
	[ "$(parity_get "get pod -n parity-tab np-client -o name")" = pod/np-client ]
}

# np_cross_in <docker node>: np-client of tab to a web pod of the Docker node
# behind a deny policy there. The tab decides at the dial, so this runs
# without kube-network-policies too.
np_cross_in() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" podip
	if ! np_cross_tab; then
		np_na "$res" np-cross-in
		return
	fi
	podip="$(parity_get "get pods -n $ns -l app=web -o jsonpath={.items[0].status.podIP}")"
	if ! np_wait tab np-client "http://$podip:8080" answer "np-cross-in, no policy"; then
		printf 'np-cross-in\tno answer without a policy\n' >>"$res"
		return
	fi
	np_apply "$ns" np-cross "$NP_DENY"
	np_wait tab np-client "http://$podip:8080" timeout np-cross-in
	printf 'np-cross-in\t%s\n' "$(np_one tab np-client "http://$podip:8080")" >>"$res"
	np_delete "$ns" np-cross
}

# np_cross_out <docker node>: np-client of the Docker node to a web pod of
# tab behind a deny policy there. The tab decides, so this runs without
# kube-network-policies too.
np_cross_out() {
	local node=$1 res="$OUT/parity-$1.tsv" podip
	if ! np_cross_tab; then
		np_na "$res" np-cross-out
		return
	fi
	podip="$(parity_get "get pods -n parity-tab -l app=web -o jsonpath={.items[0].status.podIP}")"
	if ! np_wait "$node" np-client "http://$podip:8080" answer "np-cross-out, no policy"; then
		printf 'np-cross-out\tno answer without a policy\n' >>"$res"
		return
	fi
	np_apply parity-tab np-cross "$NP_DENY"
	np_wait "$node" np-client "http://$podip:8080" timeout np-cross-out
	printf 'np-cross-out\t%s\n' "$(np_one "$node" np-client "http://$podip:8080")" >>"$res"
	np_delete parity-tab np-cross
}
