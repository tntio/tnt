package api

import "testing"

// candidates are the things a person may name.
func candidates() []Identity {
	return []Identity{
		{ID: "box_1", Name: "web"},
		{ID: "box_2", Name: "api"},
		{ID: "box_3", Name: "web"},
	}
}

func TestResolve_LooksInTheIDsFirst(t *testing.T) {
	found, err := Resolve("box_2", candidates())
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if found.ID != "box_2" {
		t.Errorf("ID = %q, want %q", found.ID, "box_2")
	}
	if found.Name != "api" {
		t.Errorf("Name = %q, want %q", found.Name, "api")
	}
}

func TestResolve_AUniqueNameIsUsed(t *testing.T) {
	found, err := Resolve("api", candidates())
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if found.ID != "box_2" {
		t.Errorf("ID = %q, want %q", found.ID, "box_2")
	}
}

func TestResolve_TheIDBeatsTheName(t *testing.T) {
	// A thing whose id happens to be another thing's name: the id
	// wins, because it is the one thing that cannot be ambiguous.
	things := []Identity{
		{ID: "web", Name: "first"},
		{ID: "box_2", Name: "web"},
	}

	found, err := Resolve("web", things)
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if found.ID != "web" {
		t.Errorf("ID = %q, want %q", found.ID, "web")
	}
}

func TestResolve_AnAmbiguousNameIsAnError(t *testing.T) {
	_, err := Resolve("web", candidates())
	if err == nil {
		t.Fatal("a name that two things carry should have been refused")
	}
	if !Ambiguous(err) {
		t.Errorf("error = %v, want it to say the name is ambiguous", err)
	}
	ids := MatchedIDs(err)
	if len(ids) != 2 {
		t.Fatalf("the error names %v, want both boxes", ids)
	}
	if ids[0] != "box_1" || ids[1] != "box_3" {
		t.Errorf("the error names %v, want box_1 and box_3", ids)
	}
}

func TestResolve_NotFoundIsAnError(t *testing.T) {
	_, err := Resolve("ghost", candidates())
	if err == nil {
		t.Fatal("a name nothing carries should have been refused")
	}
	if Ambiguous(err) {
		t.Errorf("error = %v, want it not to say the name is ambiguous", err)
	}
	if len(MatchedIDs(err)) != 0 {
		t.Errorf("the error names %v, want nothing", MatchedIDs(err))
	}
}

func TestResolve_AnEmptyNameIsAnError(t *testing.T) {
	if _, err := Resolve("  ", candidates()); err == nil {
		t.Fatal("an empty identity should have been refused")
	}
}

func TestResolveID_ReturnsTheID(t *testing.T) {
	id, err := ResolveID("api", candidates())
	if err != nil {
		t.Fatalf("ResolveID failed: %v", err)
	}
	if id != "box_2" {
		t.Errorf("id = %q, want %q", id, "box_2")
	}
}
