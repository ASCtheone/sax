package apiserver

import (
	"context"

	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/objectmeta"
	apiextvalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/cel/common"
)

// validateObject checks obj as Kubernetes' custom resource strategy does.
// On update (old set) it ratchets: a value unchanged from old isn't
// refused for breaking the schema or a rule, so tightening a CRD keeps
// its old objects writable.
func (cs *customSchema) validateObject(obj, old map[string]any) field.ErrorList {
	ctx := context.Background()
	var errs field.ErrorList
	var ruleOpts []schemacel.Option
	var oldObj any
	if old == nil {
		errs = apiextvalidation.ValidateCustomResource(nil, obj, cs.validator)
		errs = append(errs, listtype.ValidateListSetsAndMaps(nil, cs.structural, obj)...)
	} else {
		oldObj = old
		correlated := common.NewCorrelatedObject(obj, old, &model.Structural{Structural: cs.structural})
		ruleOpts = append(ruleOpts, schemacel.WithRatcheting(correlated))
		errs = apiextvalidation.ValidateCustomResourceUpdate(nil, obj, old, cs.validator, apiextvalidation.WithRatcheting(correlated))
		if len(listtype.ValidateListSetsAndMaps(nil, cs.structural, old)) == 0 {
			errs = append(errs, listtype.ValidateListSetsAndMaps(nil, cs.structural, obj)...)
		}
	}
	errs = append(errs, objectmeta.Validate(ctx, nil, obj, cs.structural, true)...)
	if cs.rules == nil {
		return errs
	}
	if blocked(errs) {
		return append(errs, field.Invalid(nil, nil, "some validation rules were not checked because the object was invalid; correct the existing errors to complete validation"))
	}
	ruleErrs, _ := cs.rules.Validate(ctx, nil, cs.structural, obj, oldObj, celconfig.RuntimeCELCostBudget, ruleOpts...)
	return append(errs, ruleErrs...)
}

// blocked is whether errs leave the object too broken for its rules, as
// Kubernetes judges it: rules then aren't run.
func blocked(errs field.ErrorList) bool {
	for _, e := range errs {
		switch e.Type {
		case field.ErrorTypeNotSupported, field.ErrorTypeRequired, field.ErrorTypeTooLong, field.ErrorTypeTooMany, field.ErrorTypeTypeInvalid:
			return true
		}
	}
	return false
}
