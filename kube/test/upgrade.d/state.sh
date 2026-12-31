# shellcheck shell=sh
# sourced by upgrade.sh: what of namespace upg must outlive the upgrade.

# snapshot DIR [KUBECONFIG]: in DIR, upg's objects (kind, name, uid;
# for the Secret and ConfigMap their resource version too: the upgrade
# rewrites no object it doesn't change), their data, the pods (uid,
# node, restarts, containers: an agent that restarts a container changes
# its id) and the claim's stamp; columns squeezed: their widths follow
# the longest name, and new objects (kube-root-ca.crt) are left out
snapshot() {
	d=$1 skc=${2:-$kc}
	mkdir -p "$d"
	kinds=deployments,statefulsets,services,secrets,configmaps,persistentvolumeclaims
	[ "$has_crd" = 0 ] || kinds=$kinds,gadgets.example.com
	[ "$has_rbac" = 0 ] || kinds=$kinds,serviceaccounts,roles,rolebindings
	kubectl --kubeconfig "$skc" -n upg get "$kinds" --no-headers \
		-o custom-columns='K:.kind,N:.metadata.name,U:.metadata.uid' | grep -v -e ' probe ' -e kube-root-ca | awk '{$1=$1};1' | sort >"$d/objects"
	[ -s "$d/objects" ] || dump "upg's objects through $skc"
	{
		kubectl --kubeconfig "$skc" -n upg get secret s -o jsonpath='{.metadata.resourceVersion} {.data}{"\n"}'
		kubectl --kubeconfig "$skc" -n upg get configmap conf -o jsonpath='{.metadata.resourceVersion} {.data}{"\n"}'
		[ "$has_crd" = 0 ] || kubectl --kubeconfig "$skc" -n upg get gadget g1 -o jsonpath='{.spec}{"\n"}'
	} >"$d/data" || dump "upg's data through $skc"
	kubectl --kubeconfig "$skc" -n upg get pods --no-headers -o custom-columns='N:.metadata.name,U:.metadata.uid,NODE:.spec.nodeName,R:.status.containerStatuses[*].restartCount,C:.status.containerStatuses[*].containerID' |
		awk '{$1=$1};1' | sort >"$d/pods" || dump "upg's pods through $skc"
	kubectl --kubeconfig "$skc" -n upg exec vol-0 -- cat /data/stamp >"$d/stamp" || dump "the claim's stamp through $skc"
}

# same BEFORE AFTER WHAT: the snapshots agree on WHAT (a file of theirs)
same() {
	diff -u "$1/$3" "$2/$3" || dump "upg's $3 changed in the upgrade ($2)"
}
