// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

const profileChangeKey = "message_profile_change"

type profileReview struct {
	Impact  gen.ProfileImpact          `json:"impact"`
	ETag    string                     `json:"etag"`
	Request gen.ConfirmedProfileChange `json:"request"`
}

func managedAttribute() schema.StringAttribute {
	return schema.StringAttribute{Computed: true, MarkdownDescription: "The management mark read from Muster. The next apply sets it to terraform, including after import."}
}

func reviewAttribute() schema.StringAttribute {
	return schema.StringAttribute{Computed: true, MarkdownDescription: "Fingerprint of the last Message profile review or the original version on direct adoption. A different impact invalidates the plan."}
}

// The mark is a planned change even on a freshly imported, otherwise identical object.
// The fingerprint binds the public plan too, if a CLI asks to plan the update again.
func planManagement(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var review types.String
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("profile_change_id"), &review)...)
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("profile_change_id"), review)...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("managed_by"), types.StringValue(ManagedBy))...)
}

func onlyProfileChange(req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse, allowed ...string) bool {
	var before, after map[string]tftypes.Value
	if req.State.Raw.As(&before) != nil || resp.Plan.Raw.As(&after) != nil {
		resp.Diagnostics.AddError("Cannot compare the planned settings", "Run a new plan before changing the Message profile.")
		return false
	}
	for k, v := range after {
		if k == "etag" || k == "managed_by" || k == "profile_change_id" || slices.Contains(allowed, k) || before[k].Equal(v) {
			continue
		}
		resp.Diagnostics.AddAttributeError(path.Root(k), "Plan one Message profile operation at a time",
			"Apply unrelated edits in a separate plan. Muster confirms only the displayed operation.")
	}
	return !resp.Diagnostics.HasError()
}

func validateOwnerID(owner types.String, diags *diag.Diagnostics) {
	if known(owner) && !canonicalProfileID(owner.ValueString()) {
		diags.AddAttributeError(path.Root("owning_team_id"), "Noncanonical owning Team ID", profileIDHint)
	}
}

// The server normalizes aliases in every public ID. Check the complete
// operation before review and again when applying a saved plan.
func validateChangeIDs(op gen.ProfileChange, diags *diag.Diagnostics) {
	check := func(field string, id types.String) {
		if known(id) && !canonicalProfileID(id.ValueString()) {
			diags.AddError("Noncanonical public ID in "+field, profileIDHint)
		}
	}
	validateOwnerID(nullableStringOf(op.OwningTeamId), diags)
	check("route_id", stringOf(op.RouteId))
	check("profile_id", nullableStringOf(op.ProfileId))
	check("default_profile_id", stringOf(op.DefaultProfileId))
	check("block_id", stringOf(op.BlockId))
	if op.Replacements != nil {
		for i, item := range *op.Replacements {
			check(fmt.Sprintf("replacements[%d].route_id", i), types.StringValue(item.RouteId))
			check(fmt.Sprintf("replacements[%d].profile_id", i), nullableStringOf(item.ProfileId))
		}
	}
	if op.ResetRouteIds != nil {
		for i, id := range *op.ResetRouteIds {
			check(fmt.Sprintf("reset_route_ids[%d]", i), types.StringValue(id))
		}
	}
}

func impactText(p gen.ProfileImpact) string {
	p.Confirmation = nil
	text, _ := json.MarshalIndent(p, "", "  ")
	return string(text)
}

// The analysis body uses operation fields. The same fields in Terraform
// live on the initiating resource, including the Route's nested assignment.
func changeError(o Object, err error) error {
	var problem *client.Error
	if !errors.As(err, &problem) || len(problem.Problem.Errors) == 0 {
		return err
	}
	mapped := *problem
	mapped.Problem.Errors = slices.Clone(problem.Problem.Errors)
	for i, field := range mapped.Problem.Errors {
		pointer := strings.TrimPrefix(field.Pointer, "/change/")
		if pointer != field.Pointer {
			pointer = "/" + pointer
		}
		switch o.Schema {
		case &organizationSchema:
			if pointer == "/default_profile_id" {
				pointer = "/default_message_profile_id"
			}
		case &routeSchema, &defaultRouteSchema:
			if pointer == "/profile_id" || pointer == "/replacements/0/profile_id" {
				pointer = "/message_profile/profile_id"
			}
		}
		mapped.Problem.Errors[i].Pointer = pointer
	}
	return &mapped
}

func analyzeProfileChange(ctx context.Context, c *client.Client, o Object, etag string, op gen.ProfileChange,
	diags *diag.Diagnostics) *gen.ProfileImpact {
	if op.Action != gen.DeleteProfile {
		diags.Append(RequireManagedBy(&op)...)
	}
	if diags.HasError() {
		return nil
	}
	r, err := c.AnalyzeMessageProfileChangeWithResponse(ctx, &gen.AnalyzeMessageProfileChangeParams{IfMatch: &etag}, op)
	var impact *gen.ProfileImpact
	if err == nil {
		impact, _, err = answerOf(r.HTTPResponse, r.Body, r.JSON200, func(p *gen.ProfileImpact) *string { return &p.Etag })
	}
	if err != nil {
		diags.Append(o.ErrorDiagnostics(ctx, "analyze", changeError(o, err))...)
		return nil
	}
	if impact.Etag != etag || etag == "" || impact.Action != string(op.Action) || impact.Applied {
		diags.Append(o.PreconditionFailed())
		return nil
	}
	if !impact.Complete || impact.Confirmation == nil || *impact.Confirmation == "" {
		diags.AddError("Message profile change needs replacements",
			"Choose each required Route replacement and Organization default before planning again.\n"+impactText(*impact))
		return nil
	}
	return impact
}

// The confirmation is opaque and must never reach a diagnostic or public state.
// A delete has no planned attributes, so keep the complete request in planned private data.
func reviewProfileChange(ctx context.Context, c *client.Client, o Object, etag string, op gen.ProfileChange,
	resp *resource.ModifyPlanResponse) *gen.ProfileImpact {
	validateChangeIDs(op, &resp.Diagnostics)
	if op.Action != gen.DeleteProfile {
		resp.Diagnostics.Append(RequireManagedBy(&op)...)
	}
	if !profilesReady(ctx, c, &resp.Diagnostics) {
		return nil
	}
	// Some CLIs ask for another plan before applying a saved change. If
	// they pass its private data back, keep the original review and ETag.
	saved, d := resp.Private.GetKey(ctx, profileChangeKey)
	resp.Diagnostics.Append(d...)
	if len(saved) > 0 {
		var prior profileReview
		if json.Unmarshal(saved, &prior) != nil || !prior.matches(op, etag) || !prior.Impact.Complete {
			resp.Diagnostics.AddError("Message profile review has changed", "Run a new plan before applying.")
			return nil
		}
		if !resp.Plan.Raw.IsNull() {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("profile_change_id"), reviewFingerprint(saved))...)
		}
		return &prior.Impact
	}
	impact := analyzeProfileChange(ctx, c, o, etag, op, &resp.Diagnostics)
	if impact == nil {
		return nil
	}
	review := profileReview{ETag: etag, Request: gen.ConfirmedProfileChange{Change: op, Confirmation: impact.Confirmation}}
	review.Impact = *impact
	review.Impact.Confirmation = nil
	raw, err := json.Marshal(review)
	if err != nil {
		resp.Diagnostics.AddError("Cannot save Message profile change", err.Error())
		return nil
	}
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, profileChangeKey, raw)...)
	if !resp.Plan.Raw.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("profile_change_id"), reviewFingerprint(raw))...)
	}
	resp.Diagnostics.AddWarning("Review Message profile changes before applying",
		"Applying this plan confirms the following effects, including removed settings and saved positions. "+
			"The CLI can check the analysis again before writing. If it reports an inconsistent final plan at "+
			".profile_change_id, discard the saved plan and review a new one.\n"+impactText(*impact))
	return impact
}

func reviewFingerprint(raw []byte) types.String {
	return types.StringValue(fmt.Sprintf("%x", sha256.Sum256(raw)))
}

type changePrivate interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

func (p profileReview) matches(op gen.ProfileChange, etag string) bool {
	if p.ETag == "" || p.ETag != etag || p.Request.Confirmation == nil || *p.Request.Confirmation == "" {
		return false
	}
	a, err := json.Marshal(p.Request.Change)
	b, other := json.Marshal(op)
	return err == nil && other == nil && bytes.Equal(a, b)
}

func applyProfileChange(ctx context.Context, c *client.Client, o Object, etag string, op gen.ProfileChange,
	private changePrivate, plan *tfsdk.Plan, diags *diag.Diagnostics) {
	validateChangeIDs(op, diags)
	if diags.HasError() {
		return
	}
	if op.Action != gen.DeleteProfile {
		diags.Append(RequireManagedBy(&op)...)
	}
	raw, d := private.GetKey(ctx, profileChangeKey)
	diags.Append(d...)
	if len(raw) > 0 {
		diags.Append(private.SetKey(ctx, profileChangeKey, nil)...)
	}
	var review profileReview
	valid := json.Unmarshal(raw, &review) == nil && review.matches(op, etag)
	if plan != nil {
		var fingerprint types.String
		diags.Append(plan.GetAttribute(ctx, path.Root("profile_change_id"), &fingerprint)...)
		valid = valid && reviewFingerprint(raw).Equal(fingerprint)
	}
	if !valid {
		diags.AddError("Message profile change has no matching confirmation", "Run a new plan and review the entire change before applying.")
		return
	}
	if !profilesReady(ctx, c, diags) {
		return
	}
	r, err := c.ApplyMessageProfileChangeWithResponse(ctx, &gen.ApplyMessageProfileChangeParams{IfMatch: review.ETag}, review.Request)
	if err == nil {
		err = client.CheckResponse(r.HTTPResponse, r.Body)
	}
	if err != nil {
		// An intermediary can echo the submitted body in an error response.
		// Keep the HTTP status but never pass such a response on to the CLI.
		for _, d := range o.ErrorDiagnostics(ctx, "confirm", changeError(o, err)) {
			if strings.Contains(d.Summary()+d.Detail(), *review.Request.Confirmation) {
				diags.AddError("Cannot confirm Message profile change",
					fmt.Sprintf("Muster answered %d. Check permissions and run a new plan.", client.StatusOf(err)))
				continue
			}
			diags.Append(d)
		}
		return
	}
	if r.JSON200 == nil || !r.JSON200.Applied {
		diags.AddError("Muster did not confirm the Message profile change", "Read the current settings and run a new plan.")
	}
}

// Direct adoption is limited to an unchanged choice. Create cannot read
// planned private data, so any real operation needs import and an update.
// The prefix excludes plans made before this restriction.
const adoptionPrefix = "adopt-unchanged:"

func planAdoption(ctx context.Context, tag string, resp *resource.ModifyPlanResponse) {
	if resp.Diagnostics.HasError() {
		return
	}
	if tag == "" {
		resp.Diagnostics.AddError("Missing ETag for adoption", "Refresh the singleton before saving this plan.")
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("profile_change_id"), types.StringValue(adoptionPrefix+tag))...)
}

func adoptionETag(review types.String, diags *diag.Diagnostics) string {
	tag, ok := strings.CutPrefix(review.ValueString(), adoptionPrefix)
	if !ok || tag == "" {
		diags.AddError("Missing planned Message profile version", "Run a new plan before adopting this singleton.")
		return ""
	}
	return tag
}

func importBeforeChange(o Object, resourceName string, diags *diag.Diagnostics) {
	diags.AddError("Import the "+o.Kind+" before changing its Message profile",
		"Run terraform import "+resourceName+".this default (or tofu import with the same arguments), using your resource address. Then run a new plan and review the entire change.")
}
