#!/bin/bash
# shellcheck disable=SC2154 # step and OUT come from check.sh
# parity-svc.sh: the set svc of the step parity. parity.sh sources it; the
# objects are in parity-svc.yaml. Services beyond the plain ClusterIP of the
# set base:
#
#   affinity       20 requests to a ClusterIP Service with sessionAffinity
#                  ClientIP all reach one endpoint
#   affinity-np    ... through its NodePort on the client's node IP
#                  (kube-proxy applies the affinity in the chain of the
#                  Service, so for NodePorts too)
#   svc-noep       a Service whose selector matches no pod refuses the
#                  connection (kube-proxy: REJECT); it does not time out
#   dead-endpoint  20 requests to a Service with two ready endpoints, one of
#                  which does not listen: some answer, some are refused.
#                  kube-proxy does not try the other endpoint.
#   host-dead-endpoint
#                  ... the same from hostclient-svc, a hostNetwork pod, to
#                  the ClusterIP of dead. On tab and the worker node this is
#                  the host path (the terminal of the tab takes it too): its
#                  proxy tries the next endpoint, so every request answers.
#                  A known difference until #133.
#
# The new pods have names that start with web- when they answer
# (parity_outcome), but never the label app=web: the cases headless and
# endpoints of the set base count those pods. The pod dead-1 does not answer,
# so its name has no web- on purpose.

# shellcheck disable=SC2034 # step_parity reads PARITY_CASES_<set>
PARITY_CASES_svc=(
	"affinity|sessionAffinity ClientIP, 20 requests|one endpoint, 20/20"
	"affinity-np|sessionAffinity ClientIP through the NodePort, 20 requests|one endpoint, 20/20"
	"svc-noep|Service without endpoints|refused"
	"dead-endpoint|a ready endpoint that does not listen, 20 requests|answers and refused"
	"host-dead-endpoint|hostNetwork pod to a Service with a dead endpoint, 20 requests|answers and refused"
)

# README.md, "Limits": on the host path (the terminal of the tab and
# hostNetwork pods) the proxy of the tab tries the next endpoint when one
# refuses the connection; kube-proxy does not. Issue #133 removes both.
PARITY_KNOWN["host-dead-endpoint:tab"]="answers only|the proxy of the tab tries the next endpoint, #133"
PARITY_KNOWN["host-dead-endpoint:worker"]="answers only|the proxy of the tab tries the next endpoint, #133"

# parity_ready <ns> <service>: the number of ready endpoints of the Service.
parity_ready() {
	parity_get "get endpointslice -n $1 -l kubernetes.io/service-name=$2 -o jsonpath='{range .items[*].endpoints[?(@.conditions.ready==true)]}{.addresses[0]}{\" \"}{end}'" | wc -w
}

# parity_set_svc <node>: runs the cases of the set svc on the node and adds
# "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_set_svc() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" ip np nodeip deadip n out got=()
	ip="$(parity_get "get svc -n $ns web-aff -o jsonpath={.spec.clusterIP}")"
	np="$(parity_get "get svc -n $ns web-aff-np -o jsonpath={.spec.ports[0].nodePort}")"
	deadip="$(parity_get "get svc -n $ns dead -o jsonpath={.spec.clusterIP}")"
	nodeip="$(parity_get "get node $node -o wide --no-headers" | awk '{print $6}')"
	echo "$node, set svc: web-aff ClusterIP $ip, web-aff-np NodePort $np, dead ClusterIP $deadip, node IP $nodeip" >>"$OUT/$step.txt"
	parity_barrier "$node" "http://$ip" answer "http://$nodeip:$np" answer http://noep refused http://dead both >/dev/null
	# The host path has a barrier of its own: on tab and the worker node it
	# is another proxy. "answer", because there it never refuses (#133).
	PARITY_POD=hostclient-svc parity_barrier "$node" "http://$deadip" answer >/dev/null

	# With one ready endpoint, affinity would pass without testing anything.
	# web-aff-np has the same selector.
	n="$(parity_ready "$ns" web-aff)"
	if [ "$n" != 2 ]; then
		printf 'affinity\tonly %s ready endpoint(s)\n' "$n" >>"$res"
		printf 'affinity-np\tonly %s ready endpoint(s)\n' "$n" >>"$res"
	else
		out="$(parity_exec "$node" "$(parity_req "http://$ip" 20)")"
		mapfile -t got < <(parity_outcomes "$out")
		printf 'affinity\t%s\n' "$(parity_order "${got[@]}")" >>"$res"
		out="$(parity_exec "$node" "$(parity_req "http://$nodeip:$np" 20)")"
		mapfile -t got < <(parity_outcomes "$out")
		printf 'affinity-np\t%s\n' "$(parity_order "${got[@]}")" >>"$res"
	fi
	out="$(parity_exec "$node" "$(parity_req http://noep)")"
	mapfile -t got < <(parity_outcomes "$out")
	if [ ${#got[@]} = 1 ]; then
		printf 'svc-noep\t%s\n' "${got[0]}" >>"$res"
	else
		printf 'svc-noep\t%s of 1 requests: %s\n' "${#got[@]}" "$(head -1 <<<"$out" | cut -c1-60)" >>"$res"
	fi
	out="$(parity_exec "$node" "$(parity_req http://dead 20)")"
	mapfile -t got < <(parity_outcomes "$out")
	printf 'dead-endpoint\t%s\n' "$(parity_mix 20 "${got[@]}")" >>"$res"
	# The ClusterIP, not the name: the DNS of the host path is not the
	# subject here.
	out="$(parity_exec "$node" "$(parity_req "http://$deadip" 20)" hostclient-svc)"
	mapfile -t got < <(parity_outcomes "$out")
	printf 'host-dead-endpoint\t%s\n' "$(parity_mix 20 "${got[@]}")" >>"$res"
}
