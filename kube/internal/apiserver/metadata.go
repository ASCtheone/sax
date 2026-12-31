package apiserver

import (
	"net/http"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// metaV1 is the meta.k8s.io/v1 API version that PartialObjectMetadata
// and its list are in.
const metaV1 = "meta.k8s.io/v1"

// wantsMetadata is whether the client asked for objects as
// PartialObjectMetadata (client-go's metadata client, which
// controller-runtime's metadata-only watches use): the first JSON media
// range in Accept that the server can answer decides. Its protobuf ranges
// are passed over, as the server answers JSON only.
func wantsMetadata(r *http.Request) bool {
	for _, accept := range r.Header.Values("Accept") {
		for _, part := range splitAccept(accept) {
			switch part["type"] {
			case mediaJSON, "application/*", "*/*":
			default:
				continue
			}
			switch part["as"] {
			case "":
				return false
			case "PartialObjectMetadata", "PartialObjectMetadataList":
				if part["g"] == "meta.k8s.io" && part["v"] == "v1" {
					return true
				}
			default: // a Table, which wantsTable answers
				return false
			}
		}
	}
	return false
}

// partialMetadata is obj's metadata, as a PartialObjectMetadata.
func partialMetadata(obj runtime.Object) (*metav1.PartialObjectMetadata, error) {
	pom := &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: metaV1}}
	if a, ok := obj.(metav1.ObjectMetaAccessor); ok {
		if om, ok := a.GetObjectMeta().(*metav1.ObjectMeta); ok {
			om.DeepCopyInto(&pom.ObjectMeta)
			return pom, nil
		}
	}
	m, err := meta.Accessor(obj) // unstructured
	if err != nil {
		return nil, err
	}
	pom.ObjectMeta = meta.AsPartialObjectMetadata(m).ObjectMeta
	return pom, nil
}

// partialMetadataList is objs' metadata, as a PartialObjectMetadataList.
func partialMetadataList(objs []runtime.Object, lm metav1.ListMeta) (*metav1.PartialObjectMetadataList, error) {
	l := &metav1.PartialObjectMetadataList{TypeMeta: metav1.TypeMeta{Kind: "PartialObjectMetadataList", APIVersion: metaV1},
		ListMeta: lm, Items: make([]metav1.PartialObjectMetadata, 0, len(objs))}
	for _, obj := range objs {
		pom, err := partialMetadata(obj)
		if err != nil {
			return nil, err
		}
		l.Items = append(l.Items, *pom)
	}
	return l, nil
}
