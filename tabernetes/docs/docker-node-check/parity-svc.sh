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
)

# parity_set_svc <node>: runs the cases of the set svc on the node and adds
# "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_set_svc() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" ip np nodeip out got=()
	ip="$(parity_get "get svc -n $ns web-aff -o jsonpath={.spec.clusterIP}")"
	np="$(parity_get "get svc -n $ns web-aff-np -o jsonpath={.spec.ports[0].nodePort}")"
	nodeip="$(parity_get "get node $node -o wide --no-headers" | awk '{print $6}')"
	echo "$node, set svc: web-aff ClusterIP $ip, web-aff-np NodePort $np, node IP $nodeip" >>"$OUT/$step.txt"
	parity_barrier "$node" "http://$ip" answer "http://$nodeip:$np" answer http://noep refused http://dead both >/dev/null

	out="$(parity_exec "$node" "$(parity_req "http://$ip" 20)")"
	mapfile -t got < <(parity_outcomes "$out")
	printf 'affinity\t%s\n' "$(parity_order "${got[@]}")" >>"$res"
	out="$(parity_exec "$node" "$(parity_req "http://$nodeip:$np" 20)")"
	mapfile -t got < <(parity_outcomes "$out")
	printf 'affinity-np\t%s\n' "$(parity_order "${got[@]}")" >>"$res"
	out="$(parity_exec "$node" "$(parity_req http://noep)")"
	mapfile -t got < <(parity_outcomes "$out")
	printf 'svc-noep\t%s\n' "${got[0]:-no answer: $(head -1 <<<"$out" | cut -c1-60)}" >>"$res"
	out="$(parity_exec "$node" "$(parity_req http://dead 20)")"
	mapfile -t got < <(parity_outcomes "$out")
	printf 'dead-endpoint\t%s\n' "$(parity_mix "${got[@]}")" >>"$res"
}
