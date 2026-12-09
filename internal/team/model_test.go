package team

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func bag(t *testing.T, raw string) PolicyBag {
	t.Helper()
	parsed, err := ParsePolicyBag([]byte(raw))
	if err != nil {
		t.Fatalf("ParsePolicyBag(%s) = %v", raw, err)
	}
	return parsed
}

func TestParsePolicyBag(t *testing.T) {
	for _, raw := range []string{`{}`, `{"read_only":true}`, `{"forbid_sharing":false,"max_public_link_days":null}`,
		`{"max_public_link_days":1}`, `{"max_public_link_days":4294967295}`} {
		if _, err := ParsePolicyBag([]byte(raw)); err != nil {
			t.Errorf("ParsePolicyBag(%s) = %v, want accepted", raw, err)
		}
	}
	for _, tc := range []struct{ raw, code string }{
		{`null`, "invalid_request"}, {`[]`, "invalid_request"}, {`true`, "invalid_request"},
		{`{"no_such_knob":true}`, "unknown_policy"},
		{`{"forbid_sharing":"true"}`, "invalid_policy"}, {`{"forbid_sharing":1}`, "invalid_policy"},
		{`{"max_public_link_days":true}`, "invalid_policy"}, {`{"max_public_link_days":0}`, "invalid_policy"},
		{`{"max_public_link_days":-1}`, "invalid_policy"}, {`{"max_public_link_days":1.5}`, "invalid_policy"},
		{`{"max_public_link_days":"7"}`, "invalid_policy"}, {`{"max_public_link_days":4294967296}`, "invalid_policy"},
	} {
		_, err := ParsePolicyBag([]byte(tc.raw))
		var teamErr *Error
		if !errors.As(err, &teamErr) || teamErr.Status != 400 || teamErr.Code != tc.code {
			t.Errorf("ParsePolicyBag(%s) = %v, want 400 %s", tc.raw, err, tc.code)
		}
	}
}

func TestValidateDefaults(t *testing.T) {
	for _, tc := range []struct {
		kind, raw, want string
	}{
		{"shared", `{}`, ""}, {"shared", `{"read_only":false}`, "invalid_policy"},
		{"personal", `{"forbid_owner_role_change":true}`, "invalid_policy"},
		{"shared", `{"forbid_owner_role_change":true}`, ""},
		{"shared", `{"forbid_sharing":null}`, "invalid_policy"},
		{"vault", `{}`, "invalid_drive_kind"},
	} {
		err := ValidateDefaults(tc.kind, bag(t, tc.raw))
		var teamErr *Error
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("ValidateDefaults(%s, %s) = %v, want accepted", tc.kind, tc.raw, err)
		case tc.want != "" && (!errors.As(err, &teamErr) || teamErr.Code != tc.want):
			t.Errorf("ValidateDefaults(%s, %s) = %v, want %s", tc.kind, tc.raw, err, tc.want)
		}
	}
	// A bag that reached the service without passing the request parser is
	// validated again here, never trusted.
	for raw, want := range map[string]string{`{"no_such_knob":true}`: "unknown_policy", `{"forbid_sharing":"true"}`: "invalid_policy"} {
		err := ValidateDefaults("shared", DecodePolicyBag([]byte(raw)))
		var teamErr *Error
		if !errors.As(err, &teamErr) || teamErr.Code != want {
			t.Errorf("ValidateDefaults(%s) = %v, want %s", raw, err, want)
		}
	}
}

func TestResolvePolicies(t *testing.T) {
	def := ReadPolicies(bag(t, `{"forbid_sharing":true,"include_in_photo_index":true,"max_public_link_days":30}`))
	resolved := ResolvePolicies(def, bag(t, `{"forbid_sharing":false,"max_public_link_days":7}`))
	switch {
	case resolved.ForbidSharing, !resolved.IncludeInPhotoIndex, resolved.MaxPublicLinkDays == nil || *resolved.MaxPublicLinkDays != 7:
		t.Fatalf("ResolvePolicies = %+v", resolved)
	// A smaller cap is stricter, so only the lifted sharing ban is weaker.
	case !slices.Equal(WeakerKnobs(resolved, def, "shared"), []string{"forbid_sharing"}):
		t.Fatalf("WeakerKnobs = %v", WeakerKnobs(resolved, def, "shared"))
	case len(WeakerKnobs(resolved, resolved, "shared")) != 0:
		t.Fatal("a policy is weaker than itself")
	}
	// read_only never counts as drift, and the Owner-roster knob does not
	// apply to personal drives.
	frozen := ReadPolicies(bag(t, `{"read_only":true,"include_in_music_index":true}`))
	if knobs := WeakerKnobs(frozen, DrivePolicies{}, "personal"); !slices.Equal(knobs, []string{"include_in_music_index"}) {
		t.Fatalf("WeakerKnobs(personal) = %v", knobs)
	}
	roster := DrivePolicies{ForbidOwnerRoleChange: true}
	if knobs := WeakerKnobs(DrivePolicies{}, roster, "personal"); len(knobs) != 0 {
		t.Fatalf("forbid_owner_role_change reported on a personal drive: %v", knobs)
	}
	if knobs := WeakerKnobs(DrivePolicies{}, roster, "shared"); !slices.Equal(knobs, []string{"forbid_owner_role_change"}) {
		t.Fatalf("forbid_owner_role_change not reported on a shared drive: %v", knobs)
	}
	// No cap is the laxest day value; nothing is laxer than it.
	if knobs := WeakerKnobs(DrivePolicies{}, ReadPolicies(bag(t, `{"max_public_link_days":null}`)), "shared"); len(knobs) != 0 {
		t.Fatalf("a capped default of no cap reported drift: %v", knobs)
	}
	if knobs := WeakerKnobs(DrivePolicies{}, ReadPolicies(bag(t, `{"max_public_link_days":3}`)), "shared"); !slices.Equal(knobs, []string{"max_public_link_days"}) {
		t.Fatalf("an uncapped drive under a capped default = %v", knobs)
	}
	laxer := ReadPolicies(bag(t, `{"max_public_link_days":10}`))
	if !atLeastAsStrict(ReadPolicies(bag(t, `{"max_public_link_days":10}`)), laxer, DayCapKnob) {
		t.Fatal("an equal cap must count as at least as strict")
	}
}

func TestDriftAndPreview(t *testing.T) {
	strict := ReadPolicies(bag(t, `{"forbid_public_links":true,"include_in_photo_index":true}`))
	current := ReadPolicies(bag(t, `{"forbid_public_links":false}`))
	drives := []PolicyDriveState{
		{ID: "follows", Name: "Follows", Overrides: PolicyBag{}, Effective: ResolvePolicies(strict, PolicyBag{})},
		{ID: "overrides", Name: "Overrides", Overrides: bag(t, `{"forbid_public_links":false,"include_in_photo_index":true}`),
			Effective: ResolvePolicies(strict, bag(t, `{"forbid_public_links":false,"include_in_photo_index":true}`))},
		{ID: "empty", Name: "Empty", Overrides: PolicyBag{}, Effective: ResolvePolicies(current, PolicyBag{})},
	}
	// Live drift judges the policy in force. "overrides" loosened the link
	// ban but kept the stricter index flag; "empty" is a whole default behind
	// on the link ban only, because the stricter index flag is not weaker.
	if drift := Drift("shared", strict, drives); len(drift) != 2 ||
		!slices.Equal(drift[0].Knobs, []string{"forbid_public_links"}) || drift[0].ID != "overrides" ||
		!slices.Equal(drift[1].Knobs, []string{"forbid_public_links"}) || drift[1].ID != "empty" {
		t.Fatalf("Drift = %+v", drift)
	}
	impact := PreviewDefaults("shared", strict, current, drives)
	byKnob := map[string]PolicyKnobImpact{}
	for _, knob := range impact.ByKnob {
		byKnob[knob.Knob] = knob
	}
	if len(impact.ByKnob) != len(PolicyKnobs)-1 || slices.ContainsFunc(impact.ByKnob, func(k PolicyKnobImpact) bool { return k.Knob == "read_only" }) {
		t.Fatalf("ByKnob = %+v, want every defaultable knob", impact.ByKnob)
	}
	// follow counts only drives the change actually moves; overrides counts
	// the drives that decided the knob for themselves.
	if k := byKnob["forbid_public_links"]; k.Follows != 2 || k.Overrides != 1 {
		t.Fatalf("forbid_public_links impact = %+v", k)
	}
	if k := byKnob["include_in_photo_index"]; k.Follows != 2 || k.Overrides != 1 {
		t.Fatalf("include_in_photo_index impact = %+v", k)
	}
	if k := byKnob["forbid_sharing"]; k.Follows != 0 || k.Overrides != 0 {
		t.Fatalf("an unchanged knob reported movement: %+v", k)
	}
	switch {
	case impact.DrivesAffected != 2:
		t.Fatalf("DrivesAffected = %d, want 2", impact.DrivesAffected)
	case impact.DrivesWeakerThanDefault != 1 || len(impact.WeakerDrives) != 1 || impact.WeakerDrives[0].ID != "overrides":
		t.Fatalf("WeakerDrives = %+v", impact.WeakerDrives)
	case *impact.WeakerDrives[0].Name != "Overrides" || impact.WeakerDrives[0].Kind != "shared":
		t.Fatalf("WeakerDrives[0] = %+v", impact.WeakerDrives[0])
	}
	// A preview never mutates the caller's view of the drives.
	if drives[2].Effective.ForbidPublicLinks {
		t.Fatal("preview wrote the candidate default into the caller's drives")
	}
}

func TestPoliciesWireShape(t *testing.T) {
	raw, err := json.Marshal(ReadPolicies(bag(t, `{"forbid_cross_drive_move":true}`)))
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire) != len(PolicyKnobs) || string(wire["max_public_link_days"]) != "null" || string(wire["forbid_cross_drive_move"]) != "true" {
		t.Fatalf("typed policy wire shape = %s", raw)
	}
	if raw, _ = json.Marshal(DrivePolicies{}); string(raw) != `{"forbid_sharing":false,"forbid_external_sharing":false,"forbid_public_links":false,"forbid_cross_drive_move":false,"forbid_owner_role_change":false,"include_in_photo_index":false,"include_in_music_index":false,"read_only":false,"max_public_link_days":null,"require_public_link_password":false}` {
		t.Fatalf("zero policy wire shape = %s", raw)
	}
	raw, _ = json.Marshal(Drift("shared", ReadPolicies(bag(t, `{"forbid_sharing":true}`)), []PolicyDriveState{{ID: "d", Name: "n"}}))
	if string(raw) != `[{"id":"d","name":"n","kind":"shared","knobs":["forbid_sharing"]}]` {
		t.Fatalf("drift wire shape = %s", raw)
	}
	for level, want := range map[int]int{3: 7, 2: 4, 1: 1, 0: 0} {
		if len(Permissions(level)) != want {
			t.Fatalf("Permissions(%d) = %v", level, Permissions(level))
		}
	}
}
