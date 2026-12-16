package store

import (
	"context"
	"gitea.com/tnthub/tnt/internal/testdb"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

// newFleetBackend returns a backend with a fleet of its own.
func newFleetBackend(t *testing.T, name string) (*Store, *Backend) {
	t.Helper()
	store := NewStore(statePath(t))
	return store, backendFor(t, store, name)
}

// statePath returns the test database DSN.
func statePath(t *testing.T) string {
	t.Helper()
	return testdb.DSN(t)
}

// createFleet makes a fleet owned by the backend's account.
//
// The pool starts empty: a fleet is a pool of machines, and a test that
// needs a machine says so with addMachine.
func createFleet(t *testing.T, b *Backend, name string) *api.Fleet {
	t.Helper()
	fleet, err := b.CreateFleet(context.Background(), name, api.FleetSettings{})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	return fleet
}

// addMachine puts a connected machine into a fleet.
//
// The fleet is named by its name here — the tests talk about fleets that
// way — and the API takes its id.
func addMachine(t *testing.T, b *Backend, fleet string) {
	t.Helper()
	if _, err := b.RegisterNode(context.Background(), fleetIDOf(t, b, fleet), "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
}

// secondSystem returns a backend for a second project, appointed as an
// system project.
//
// Fleets have no owner, so some rules only make sense between two
// the system project: either may manage any fleet.
func secondSystem(t *testing.T, store *Store, name string) *Backend {
	t.Helper()
	project := ensureProject(t, store, name)
	makeSystem(t, store, project.ID)
	return NewBackend(store, project.ID)
}

// secondUser returns a backend for a second, ordinary project.
//
// The second project on a platform is not an system project: the first one
// is, because an empty database appoints nobody.
func secondUser(t *testing.T, store *Store, name string) *Backend {
	t.Helper()
	project := ensureProject(t, store, name)
	return NewBackend(store, project.ID)
}

func TestTheFirstAccountIsTheAdministrator(t *testing.T) {
	store, b := newFleetBackend(t, "tok_abc")

	// The first account on an empty platform is its system project:
	// somebody has to be able to create the fleets.
	project, err := b.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}
	if !project.System {
		t.Error("the first project should be an system project")
	}

	// The second one is not.
	other := secondUser(t, store, "tok_other")
	otherProject, err := other.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}
	if otherProject.System {
		t.Error("the second project should not be an system project")
	}
}

func TestOnlyTheAdministratorRunsTheFleetCommands(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")

	// An ordinary project: the second one on the platform.
	other := secondUser(t, store, "tok_other")

	checks := []struct {
		name string
		run  func() error
	}{
		{"CreateFleet", func() error {
			_, err := other.CreateFleet(context.Background(), "theirs", api.FleetSettings{})
			return err
		}},
		{"ListFleets", func() error {
			_, err := other.ListFleets(context.Background())
			return err
		}},
		{"DeleteFleet", func() error {
			return other.DeleteFleet(context.Background(), fleetIDOf(t, other, "team"))
		}},
		{"AddMember", func() error {
			_, err := other.AddMember(context.Background(), fleetIDOf(t, other, "team"), "")
			return err
		}},
		{"RegisterNode", func() error {
			_, err := other.RegisterNode(context.Background(), fleetIDOf(t, other, "team"), "host-1", true)
			return err
		}},
		{"ListNodes", func() error {
			_, err := other.ListNodes(context.Background(), fleetIDOf(t, other, "team"))
			return err
		}},
	}

	for _, check := range checks {
		err := check.run()
		if err == nil {
			t.Errorf("%s should have been refused for an ordinary project", check.name)
			continue
		}
		fault, _ := api.AsFault(err)
		if fault == nil || fault.Code != api.CodeSystemRequired {
			t.Errorf("%s: error = %v, want an system_required fault", check.name, err)
		}
	}

	// The owner is an system project, so the same call goes through.
	if _, err := owner.ListFleets(context.Background()); err != nil {
		t.Errorf("ListFleets failed for the system project: %v", err)
	}
}

func TestCreateFleet(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")

	fleet := createFleet(t, b, "team")
	if !strings.HasPrefix(fleet.ID, "flt_") {
		t.Errorf("ID = %q, want it to start with flt_", fleet.ID)
	}
	if fleet.Access != api.AccessNone {
		t.Errorf("Access = %q, want %q — creating a fleet grants no usage right",
			fleet.Access, api.AccessNone)
	}
	if fleet.Members != 0 {
		t.Errorf("Members = %d, want an empty roster", fleet.Members)
	}
}

// Gherkin scenario: 同名机群不能重复创建 (features/fleet.feature)
func TestCreateFleet_TheSameNameCannotBeUsedTwice(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")

	if _, err := b.CreateFleet(context.Background(), "team", api.FleetSettings{}); err == nil {
		t.Fatal("creating the same fleet twice should have failed")
	}
}

// Gherkin scenario: 系统 project 没有机群时建不了沙箱 (features/boxfleet.feature)
func TestCreateBox_NoFleetMeansNoBox(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")

	_, err := b.CreateBox(context.Background(), "web")
	if err == nil {
		t.Fatal("a box without a fleet should have been refused")
	}
	fault, ok := api.AsFault(err)
	if !ok {
		t.Fatalf("the error is not a fault: %v", err)
	}
	if fault.Code != api.CodeNoFleet {
		t.Errorf("code = %q, want %q", fault.Code, api.CodeNoFleet)
	}
}

// Gherkin scenario: 普通用户没有机群时只被告知没权限 (features/boxfleet.feature)
func TestCreateBox_AnOrdinaryUserWithoutAFleetIsOnlyToldTheyMayNot(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")

	// An ordinary project that nobody gave a fleet to. The fleet is an
	// platform concept, so it is not mentioned: the account is told
	// the one thing that matters to it — no permission.
	other := secondUser(t, store, "tok_other")

	_, err := other.CreateBox(context.Background(), "web")
	if err == nil {
		t.Fatal("an account with no fleet should have been refused")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeNoPermission {
		t.Fatalf("error = %v, want a no_permission fault", err)
	}
	if strings.Contains(fault.Message, "fleet") {
		t.Errorf("message = %q, want it not to mention fleets", fault.Message)
	}
}

// Gherkin scenario: 只有一个机群时直接用它 (features/boxfleet.feature)
func TestCreateBox_TheOnlyFleetIsUsed(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")
	addMachine(t, b, "team")
	joinFleet(t, b, "team")

	box, err := b.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "team" {
		t.Errorf("Fleet = %q, want %q", box.Fleet, "team")
	}
}

// Gherkin scenario: 非 public 的机群优先于 public 的机群 (features/boxfleet.feature)
func TestCreateBox_NotPublicComesFirst(t *testing.T) {
	store, mine := newFleetBackend(t, "tok_abc")
	createFleet(t, mine, "mine")
	joinFleet(t, mine, "mine")

	// Another account's fleet, opened to everybody — and created after
	// the first one, so it is the newest. It still loses: a non-public
	// fleet is the more specific grant.
	other := secondSystem(t, store, "tok_other")
	createFleet(t, other, "theirs")
	addMachine(t, other, "theirs")
	otherStore := NewStore(store.dsn)
	for i := range otherStore.data.Fleets {
		if otherStore.data.Fleets[i].Name == "theirs" {
			otherStore.data.Fleets[i].Public = true
		}
	}
	if err := otherStore.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	box, err := mine.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "mine" {
		t.Errorf("Fleet = %q, want %q — a non-public fleet wins", box.Fleet, "mine")
	}
}

// Gherkin scenario: 只有 public 的机群时选最新创建的 (features/boxfleet.feature)
func TestCreateBox_OnlyPublicMeansTheNewest(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "one")
	createFleet(t, b, "two")
	addMachine(t, b, "one")
	addMachine(t, b, "two")

	store := NewStore(b.store.dsn)
	for i := range store.data.Fleets {
		store.data.Fleets[i].Public = true
	}
	if err := store.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	box, err := b.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "two" {
		t.Errorf("Fleet = %q, want %q — the newest public fleet wins", box.Fleet, "two")
	}
}

// Gherkin scenario: 选中的机群没有容量也不换别的机群 (features/boxfleet.feature)
func TestCreateBox_TheChosenFleetIsKeptEvenWhenItIsFull(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "roomy")
	addMachine(t, b, "roomy")
	joinFleet(t, b, "roomy")
	createFleet(t, b, "empty") // newer, and no machine
	joinFleet(t, b, "empty")

	box, err := b.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "empty" {
		t.Errorf("Fleet = %q, want %q — the fleet is chosen before capacity", box.Fleet, "empty")
	}
	if box.State != api.BoxStateWaitingCapacity {
		t.Errorf("State = %q, want %q", box.State, api.BoxStateWaitingCapacity)
	}
}

// Gherkin scenario: 多个非 public 的机群选最新创建的 (features/boxfleet.feature)
func TestCreateBox_SeveralOfYourOwnFleetsChooseTheNewest(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "one")
	createFleet(t, b, "two")
	createFleet(t, b, "three")
	addMachine(t, b, "three")
	joinFleet(t, b, "one")
	joinFleet(t, b, "two")
	joinFleet(t, b, "three")

	box, err := b.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "three" {
		t.Errorf("Fleet = %q, want %q — the newest fleet wins", box.Fleet, "three")
	}
}

func TestCreateBox_AnOrdinaryUserSeesNoFleets(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")
	addMachine(t, owner, "team")
	other := secondUser(t, store, "tok_other")

	// Give the account usage rights, without making it an system project.
	ownerStore := NewStore(store.dsn)
	userID := mustProjectID(t, ownerStore, "tok_other")
	for i := range ownerStore.data.Fleets {
		if ownerStore.data.Fleets[i].Name == "team" {
			ownerStore.data.Fleets[i].Members = append(ownerStore.data.Fleets[i].Members, userID)
		}
	}
	if err := ownerStore.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	box, err := other.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "" {
		t.Errorf("Fleet = %q, want it empty — an ordinary project is not told", box.Fleet)
	}

	boxes, err := other.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}
	if len(boxes) != 1 || boxes[0].Fleet != "" {
		t.Errorf("boxes = %v, want no fleet on any of them", boxes)
	}
}

func TestAUserOnTheListMayUseTheFleet(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")

	// The account owns no fleet of its own: the only one it may use is
	// the one the owner opened up.
	other := secondSystem(t, store, "tok_other")
	addMachine(t, owner, "team")

	// The system project edits the state by hand: the account goes on the
	// fleet's member list.
	otherStore := NewStore(store.dsn)
	userID := mustProjectID(t, otherStore, "tok_other")
	for i := range otherStore.data.Fleets {
		if otherStore.data.Fleets[i].Name == "team" {
			otherStore.data.Fleets[i].Members = append(otherStore.data.Fleets[i].Members, userID)
		}
	}
	if err := otherStore.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	box, err := other.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "team" {
		t.Errorf("Fleet = %q, want %q", box.Fleet, "team")
	}
}

// Gherkin scenario: 任何系统 project 都能删除机群 (features/fleet.feature)
func TestDeleteFleet_AnyAdministratorMayDeleteIt(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")

	other := secondSystem(t, store, "tok_other")
	createFleet(t, other, "theirs")

	// Fleets have no owner: the second system project may delete the
	// first one's fleet as readily as its own.
	if err := other.DeleteFleet(context.Background(), fleetIDOf(t, other, "team")); err != nil {
		t.Fatalf("DeleteFleet failed: %v", err)
	}
}

// Gherkin scenario: 机群里还有机器时不能删 (features/fleet.feature)
func TestDeleteFleet_ItCannotBeDeletedWhileItHasMachines(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")
	addMachine(t, b, "team")

	// The machines are the fleet's members: a pool with machines in it is
	// not empty.
	err := b.DeleteFleet(context.Background(), fleetIDOf(t, b, "team"))
	if err == nil {
		t.Fatal("a fleet that still has machines should not have been deleted")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeFleetNotEmpty {
		t.Errorf("error = %v, want a fleet_not_empty fault", err)
	}
}

// Gherkin scenario: 机群里还有沙箱时不能删 (features/fleet.feature)
func TestDeleteFleet_ItCannotBeDeletedWhileItHasBoxes(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")
	addMachine(t, b, "team")
	joinFleet(t, b, "team")
	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	err := b.DeleteFleet(context.Background(), fleetIDOf(t, b, "team"))
	if err == nil {
		t.Fatal("a fleet that still holds boxes should not have been deleted")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeFleetNotEmpty {
		t.Errorf("error = %v, want a fleet_not_empty fault", err)
	}
}

// Gherkin scenario: 上了名单就是成员 (features/fleet.feature)
func TestAddMember_AnyAdministratorMayAdd(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")

	other := secondSystem(t, store, "tok_other")
	createFleet(t, other, "theirs")

	// Fleets have no owner: the second system project adds itself to the
	// first one's fleet.
	fleet, err := other.AddMember(context.Background(), fleetIDOf(t, other, "team"), "")
	if err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}
	if fleet.Access != api.AccessMember {
		t.Errorf("Access = %q, want %q", fleet.Access, api.AccessMember)
	}
	if fleet.Members != 1 {
		t.Errorf("Members = %d, want 1", fleet.Members)
	}

	// Adding the same account twice changes nothing.
	fleet, err = other.AddMember(context.Background(), fleetIDOf(t, other, "team"), "")
	if err != nil {
		t.Fatalf("the second AddMember failed: %v", err)
	}
	if fleet.Members != 1 {
		t.Errorf("Members = %d, want 1 — adding twice must not double up", fleet.Members)
	}

	// And it can be taken off again.
	if err := other.RemoveMember(context.Background(), fleetIDOf(t, other, "team"), ""); err != nil {
		t.Fatalf("RemoveMember failed: %v", err)
	}
	members, err := other.ListMembers(context.Background(), fleetIDOf(t, other, "team"))
	if err != nil {
		t.Fatalf("ListMembers failed: %v", err)
	}
	if len(members) != 0 {
		t.Errorf("members = %v, want an empty list", members)
	}
}

// Gherkin scenario: 成员只有使用权，没有系统身份 (features/fleet.feature)
func TestUseIsNotMembership(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")

	other := secondSystem(t, store, "tok_other")
	createFleet(t, other, "theirs")

	// The owner opens the fleet to everybody.
	ownerStore := NewStore(store.dsn)
	for i := range ownerStore.data.Fleets {
		if ownerStore.data.Fleets[i].Name == "team" {
			ownerStore.data.Fleets[i].Public = true
		}
	}
	if err := ownerStore.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	// The other account may use the fleet…
	fleets, err := other.ListFleets(context.Background())
	if err != nil {
		t.Fatalf("ListFleets failed: %v", err)
	}
	if len(fleets) != 2 {
		t.Fatalf("fleets = %v, want both the public one and its own", fleets)
	}
	for _, f := range fleets {
		if f.Name == "team" && f.Access != api.AccessPublic {
			t.Errorf("Access = %q, want %q", f.Access, api.AccessPublic)
		}
	}

	// …but it is not on the roster.
	ownerStore = NewStore(store.dsn)
	for _, f := range ownerStore.data.Fleets {
		if f.Name == "team" && len(f.Members) != 0 {
			t.Errorf("Members = %v, want the roster to be empty", f.Members)
		}
	}
}

func TestListFleets_TheAdministratorSeesEveryFleet(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "mine")

	other := secondSystem(t, store, "tok_other")
	createFleet(t, other, "theirs")

	fleets, err := owner.ListFleets(context.Background())
	if err != nil {
		t.Fatalf("ListFleets failed: %v", err)
	}
	if len(fleets) != 2 {
		t.Fatalf("fleets = %v, want both — fleets have no owner", fleets)
	}
}

// Gherkin scenario: 成员不能删别的 project 的沙箱 (features/fleet.feature)
// TestDeleteBox_OthersInTheFleetCannotDeleteIt is the isolation.
//
// A fleet is a pool of machines: being a member says a project may put
// its own boxes on them. It says nothing about the boxes other projects
// put there — those are theirs, and nobody else may delete them.
func TestDeleteBox_OthersInTheFleetCannotDeleteIt(t *testing.T) {
	store, owner := newFleetBackend(t, "tok_abc")
	createFleet(t, owner, "team")
	addMachine(t, owner, "team")
	joinFleet(t, owner, "team")
	if _, err := owner.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	other := secondUser(t, store, "tok_other")

	// An ordinary project that is not on the member list may not touch
	// the fleet.
	if _, _, err := other.DeleteBox(context.Background(), boxIDOf(t, owner, "web")); err == nil {
		t.Fatal("deleting a box in a fleet the account cannot use should have been refused")
	}

	// Add it as a member: it may use the machines now, and the box is
	// still not its own.
	otherStore := NewStore(store.dsn)
	userID := mustProjectID(t, otherStore, "tok_other")
	for i := range otherStore.data.Fleets {
		if otherStore.data.Fleets[i].Name == "team" {
			otherStore.data.Fleets[i].Members = append(otherStore.data.Fleets[i].Members, userID)
		}
	}
	if err := otherStore.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	if _, _, err := other.DeleteBox(context.Background(), boxIDOf(t, owner, "web")); err == nil {
		t.Fatal("deleting another project's box should have been refused")
	}
}

func TestRegisterNode_TheSameMachineIsRegisteredOnce(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")

	first, err := b.RegisterNode(context.Background(), fleetIDOf(t, b, "team"), "host-1", true)
	if err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	second, err := b.RegisterNode(context.Background(), fleetIDOf(t, b, "team"), "host-1", true)
	if err != nil {
		t.Fatalf("the second RegisterNode failed: %v", err)
	}
	if first.ID != second.ID {
		t.Errorf("the node changed identity: %q then %q", first.ID, second.ID)
	}

	nodes, err := b.ListNodes(context.Background(), fleetIDOf(t, b, "team"))
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	if len(nodes) != 1 {
		t.Errorf("got %d nodes, want 1", len(nodes))
	}
}

// Gherkin scenario: 自己建的机群也得有用权才能放箱子 (features/boxfleet.feature)
// TestCreateBox_TheAdministratorNeedsUseToo is the rule.
//
// The system project manages the fleets — it creates them, it puts the
// machines in them — but using one is a separate thing: it has to be on
// the member list, like anybody else. Creating a fleet is not what grants
// the right.
func TestCreateBox_TheAdministratorNeedsUseToo(t *testing.T) {
	store, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")
	addMachine(t, b, "team")

	// The second system project is on no member list, and the fleet is not
	// public: it may manage the fleet, but it may not put a box on it.
	other := secondSystem(t, store, "tok_other")
	_, err := other.CreateBox(context.Background(), "web")
	if err == nil {
		t.Fatal("a system project with no usage right should have been refused")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeNoPermission {
		t.Fatalf("error = %v, want a no_permission fault", err)
	}

	// On the member list, it may.
	joinFleet(t, other, "team")
	box, err := other.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Fleet != "team" {
		t.Errorf("Fleet = %q, want %q", box.Fleet, "team")
	}
}

func TestAddMember_AnUnknownAccount(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")

	_, err := b.AddMember(context.Background(), fleetIDOf(t, b, "team"), "u_nobody")
	if err == nil {
		t.Fatal("adding an account that does not exist should have failed")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeProjectNotFound {
		t.Errorf("error = %v, want a project_not_found fault", err)
	}
}

func TestRemoveMember_NotOnTheList(t *testing.T) {
	store, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")

	// An account that exists, but was never added.
	other := secondUser(t, store, "tok_other")
	project, err := other.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}

	err = b.RemoveMember(context.Background(), fleetIDOf(t, b, "team"), project.ID)
	if err == nil {
		t.Fatal("removing an account that is not a member should have failed")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeMemberNotFound {
		t.Errorf("error = %v, want a member_not_found fault", err)
	}
}

// Gherkin scenario: 公开的机群只给使用权 (features/fleet.feature)
func TestSetFleetPublic_OpenedAndClosedAgain(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")

	fleet, err := b.SetFleetPublic(context.Background(), fleetIDOf(t, b, "team"), true)
	if err != nil {
		t.Fatalf("SetFleetPublic failed: %v", err)
	}
	if !fleet.Public {
		t.Error("the fleet is still private")
	}

	fleet, err = b.SetFleetPublic(context.Background(), fleetIDOf(t, b, "team"), false)
	if err != nil {
		t.Fatalf("SetFleetPublic failed: %v", err)
	}
	if fleet.Public {
		t.Error("the fleet is still public")
	}
}

func TestRemoveNode_ByID(t *testing.T) {
	_, b := newFleetBackend(t, "tok_abc")
	createFleet(t, b, "team")

	first, err := b.RegisterNode(context.Background(), fleetIDOf(t, b, "team"), "host-1", true)
	if err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	second, err := b.RegisterNode(context.Background(), fleetIDOf(t, b, "team"), "host-2", true)
	if err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	if err := b.RemoveNode(context.Background(), fleetIDOf(t, b, "team"), first.ID); err != nil {
		t.Fatalf("RemoveNode failed: %v", err)
	}

	nodes, err := b.ListNodes(context.Background(), fleetIDOf(t, b, "team"))
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	if len(nodes) != 1 || nodes[0].ID != second.ID {
		t.Errorf("nodes = %v, want only %s", nodes, second.ID)
	}

	// The host name is not the identity: removing by a host that exists
	// is not a thing any more.
	err = b.RemoveNode(context.Background(), fleetIDOf(t, b, "team"), "host-2")
	if err == nil {
		t.Fatal("removing by host should have failed")
	}
	if fault, _ := api.AsFault(err); fault == nil || fault.Code != api.CodeNodeNotFound {
		t.Errorf("error = %v, want a node_not_found fault", err)
	}
}
