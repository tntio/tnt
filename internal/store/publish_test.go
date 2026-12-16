package store

import (
	"context"
	"gitea.com/tnthub/tnt/internal/testdb"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

// setupPublish returns a backend with one fleet, one machine and one box.
func setupPublish(t *testing.T) *Backend {
	t.Helper()

	db := NewStore(testdb.DSN(t))
	backend := backendFor(t, db, "tok_abc")
	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	joinFleet(t, backend, "team")
	if _, err := backend.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	return backend
}

func TestCreatePublish_TheBoxAndThePortAreRecorded(t *testing.T) {
	backend := setupPublish(t)

	publish, err := backend.CreatePublish(context.Background(), boxIDOf(t, backend, "web"), 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}

	if publish.ID == "" {
		t.Fatal("the publish has no id")
	}
	// The id is the label in the host name, so it has to be a DNS label.
	for _, r := range publish.ID {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			t.Errorf("the publish id %q is not a DNS label", publish.ID)
			break
		}
	}
	if publish.Port != 22 {
		t.Errorf("Port = %d, want 22", publish.Port)
	}
	if publish.Project == "" {
		t.Error("the publish does not say which project it belongs to")
	}

	// It is recorded, so the gateway can resolve the name back.
	found, ok := backend.store.FindPublish(publish.ID)
	if !ok {
		t.Fatal("the publish was not recorded")
	}
	if found.Port != 22 {
		t.Errorf("the recorded port = %d, want 22", found.Port)
	}
}

func TestCreatePublish_EachOneHasItsOwnName(t *testing.T) {
	backend := setupPublish(t)
	ctx := context.Background()

	first, err := backend.CreatePublish(ctx, boxIDOf(t, backend, "web"), 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}
	second, err := backend.CreatePublish(ctx, boxIDOf(t, backend, "web"), 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}

	// One publish is one client's way in: two clients asking for the same
	// port get two names, and one going away does not take the other with
	// it.
	if first.ID == second.ID {
		t.Fatal("two publishes got the same name")
	}

	if err := backend.DeletePublish(ctx, first.ID); err != nil {
		t.Fatalf("DeletePublish failed: %v", err)
	}
	if _, ok := backend.store.FindPublish(second.ID); !ok {
		t.Error("closing one publish closed the other")
	}
}

// Gherkin scenario: 平台拒绝给不存在的沙箱发 publish (features/box.feature)
func TestCreatePublish_TheBoxIsNotThere(t *testing.T) {
	backend := setupPublish(t)

	_, err := backend.CreatePublish(context.Background(), "box_ghost", 22)
	if err == nil {
		t.Fatal("publishing a box that does not exist should have failed")
	}
	if fault, ok := api.AsFault(err); !ok || fault.Code != api.CodeBoxNotFound {
		t.Errorf("error = %v, want a %s fault", err, api.CodeBoxNotFound)
	}
}

func TestCreatePublish_ThePortIsNotValid(t *testing.T) {
	backend := setupPublish(t)

	for _, port := range []int{0, -1, 65536} {
		_, err := backend.CreatePublish(context.Background(), boxIDOf(t, backend, "web"), port)
		if err == nil {
			t.Errorf("port %d should have been refused", port)
			continue
		}
		if !strings.Contains(err.Error(), "out of range") {
			t.Errorf("port %d: error = %v, want it to say the port is out of range", port, err)
		}
	}
}

func TestDeletePublish_OnlyTheOwnerMayDeleteIt(t *testing.T) {
	backend := setupPublish(t)
	ctx := context.Background()

	publish, err := backend.CreatePublish(ctx, boxIDOf(t, backend, "web"), 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}

	other := backendFor(t, backend.store, "tok_other")
	if _, err := other.CreatePublish(ctx, boxIDOf(t, backend, "web"), 22); err == nil {
		t.Fatal("another project should not be able to publish my box")
	}

	err = other.DeletePublish(ctx, publish.ID)
	if err == nil {
		t.Fatal("another project should not be able to close my publish")
	}
	if fault, ok := api.AsFault(err); !ok || fault.Code != api.CodeBoxForbidden {
		t.Errorf("error = %v, want a %s fault", err, api.CodeBoxForbidden)
	}
}

func TestDeletePublish_ItIsGoneAfterwards(t *testing.T) {
	backend := setupPublish(t)
	ctx := context.Background()

	publish, err := backend.CreatePublish(ctx, boxIDOf(t, backend, "web"), 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}
	if err := backend.DeletePublish(ctx, publish.ID); err != nil {
		t.Fatalf("DeletePublish failed: %v", err)
	}
	if _, ok := backend.store.FindPublish(publish.ID); ok {
		t.Error("the publish is still there after being closed")
	}
}

func TestPublishName_ItIsADomainName(t *testing.T) {
	name := PublishName("pub-1a2b3c")
	if name != "pub-1a2b3c.tnthub.app" {
		t.Errorf("PublishName = %q, want %q", name, "pub-1a2b3c.tnthub.app")
	}
}

func TestListPublishes_OnlyThisBoxs(t *testing.T) {
	backend := setupPublish(t)
	ctx := context.Background()

	port80, err := backend.CreatePublish(ctx, boxIDOf(t, backend, "web"), 80)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}
	port22, err := backend.CreatePublish(ctx, boxIDOf(t, backend, "web"), 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}

	publishes, err := backend.ListPublishes(ctx, boxIDOf(t, backend, "web"))
	if err != nil {
		t.Fatalf("ListPublishes failed: %v", err)
	}
	if len(publishes) != 2 {
		t.Fatalf("publishes = %v, want 2", publishes)
	}
	if publishes[0].Port != 22 || publishes[1].Port != 80 {
		t.Errorf("ports = %d, %d, want 22 then 80", publishes[0].Port, publishes[1].Port)
	}
	if publishes[0].Host != PublishName(port22.ID) {
		t.Errorf("Host = %q, want %q", publishes[0].Host, PublishName(port22.ID))
	}
	_ = port80
}

func TestListPublishes_TheBoxIsNotThere(t *testing.T) {
	backend := setupPublish(t)

	_, err := backend.ListPublishes(context.Background(), "box_ghost")
	if err == nil {
		t.Fatal("listing publishes of a box that does not exist should have failed")
	}
	if fault, ok := api.AsFault(err); !ok || fault.Code != api.CodeBoxNotFound {
		t.Errorf("error = %v, want a box_not_found fault", err)
	}
}

func TestDeleteBox_TheWayInGoesWithTheBox(t *testing.T) {
	backend := setupPublish(t)
	ctx := context.Background()

	publish, err := backend.CreatePublish(ctx, boxIDOf(t, backend, "web"), 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}

	deleted, gone, err := backend.DeleteBox(ctx, boxIDOf(t, backend, "web"))
	if err != nil {
		t.Fatalf("DeleteBox failed: %v", err)
	}
	if deleted.Name != "web" {
		t.Errorf("the deleted box is %q, want %q", deleted.Name, "web")
	}

	// The machine has to be told about the ports it was publishing
	// before they go, so it can stop publishing them.
	if len(gone) != 1 || gone[0].ID != publish.ID {
		t.Fatalf("the publishes that went are %v, want the one that was open", gone)
	}

	// And the name leads nowhere afterwards.
	if _, ok := backend.store.FindPublish(publish.ID); ok {
		t.Error("the publish is still there after the box was deleted")
	}
}

// TestCreateShellPublish_TheBoxItselfIsTheWayIn is the shell.
//
// A publish of the box itself has no port: the session runs in the box,
// and there is no port of it to name.
func TestCreateShellPublish_TheBoxItselfIsTheWayIn(t *testing.T) {
	backend := setupPublish(t)

	publish, err := backend.CreateShellPublish(context.Background(), boxIDOf(t, backend, "web"))
	if err != nil {
		t.Fatalf("CreateShellPublish failed: %v", err)
	}
	if publish.Kind != api.PublishKindShell {
		t.Errorf("Kind = %q, want %q", publish.Kind, api.PublishKindShell)
	}
	if publish.Port != 0 {
		t.Errorf("Port = %d, want 0 — a shell publish has no port", publish.Port)
	}

	// It is recorded, and it is recorded as what it is: the gateway
	// has to be able to tell a port from a box.
	found, ok := backend.store.FindPublish(publish.ID)
	if !ok {
		t.Fatal("the publish was not recorded")
	}
	if found.Kind != api.PublishKindShell {
		t.Errorf("the recorded kind is %q, want %q", found.Kind, api.PublishKindShell)
	}
	if found.Port != 0 {
		t.Errorf("the recorded port is %d, want 0", found.Port)
	}
}

// TestCreatePublish_APortPublishIsAPort is the other kind.
func TestCreatePublish_APortPublishIsAPort(t *testing.T) {
	backend := setupPublish(t)

	publish, err := backend.CreatePublish(context.Background(), boxIDOf(t, backend, "web"), 8080)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}
	if publish.Kind != api.PublishKindPort {
		t.Errorf("Kind = %q, want %q", publish.Kind, api.PublishKindPort)
	}
	if publish.Port != 8080 {
		t.Errorf("Port = %d, want 8080", publish.Port)
	}
}
