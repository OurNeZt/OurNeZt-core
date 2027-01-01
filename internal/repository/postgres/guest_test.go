package postgres

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	pb "github.com/OurNeZt/ournezt-core/internal/gen/proto/ournezt/v1"
	"github.com/OurNeZt/ournezt-core/internal/platform/security"
	"github.com/OurNeZt/ournezt-core/internal/repository"
	"github.com/OurNeZt/ournezt-core/internal/server"
	"github.com/OurNeZt/ournezt-core/internal/service"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestGuestLifecyclePostgres(t *testing.T) {
	f := familyInviteFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	users := NewUserRepository(f.pool)
	check(users.CreateSession(ctx, f.owner.ID, f.owner.PasswordHash, security.HashToken("fixture-token"), time.Now().Add(time.Hour)))
	// Exercise an upgrade with an existing owner, membership, session and profile.
	resourceExec(t, f, `INSERT INTO person_profiles(family_id,name,age,employment_status) VALUES ($1,'Existing',31,'full_time_employee')`, f.family.ID)
	for _, direction := range []string{"down", "up"} {
		migration, err := os.ReadFile("../../../db/migrations/000009_guest_plans." + direction + ".sql")
		check(err)
		resourceExec(t, f, string(migration))
	}
	auth := server.NewAuthServer(service.NewAuthService(users, security.DefaultArgon2Params()), users, 32, time.Hour, nil)
	store := New(f.pool)
	peopleRepo, homesRepo := NewPersonRepository(f.pool), NewHousingRepository(f.pool)
	people := server.NewPersonServer(peopleRepo, auth)
	housing := server.NewHousingServer(homesRepo, peopleRepo, auth)
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(server.InputLimitInterceptor, server.GuestInterceptor(store)))
	pb.RegisterGuestServiceServer(srv, server.GuestServer{Store: store, People: people, Housing: housing, Policy: repository.GuestPolicy{Idle: time.Hour, Maximum: 2 * time.Hour, Capacity: 2}})
	pb.RegisterPersonServiceServer(srv, people)
	pb.RegisterHousingServiceServer(srv, housing)
	pb.RegisterDashboardServiceServer(srv, server.NewDashboardServer(peopleRepo, homesRepo, auth))
	pb.RegisterAuthServiceServer(srv, auth)
	lis := bufconn.Listen(1 << 20)
	defer srv.Stop()
	go func() { _ = srv.Serve(lis) }()
	conn, err := grpc.NewClient("passthrough:///test", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	check(err)
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	guests, persons, homes := pb.NewGuestServiceClient(conn), pb.NewPersonServiceClient(conn), pb.NewHousingServiceClient(conn)
	create := &pb.CreateGuestPlanRequest{Start: &pb.CreateGuestPlanRequest_Example{Example: true}}
	_, err = guests.CreateGuestPlan(ctx, &pb.CreateGuestPlanRequest{Start: &pb.CreateGuestPlanRequest_Person{Person: &pb.PersonProfile{}}})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid seed: %v", err)
	}
	first, err := guests.CreateGuestPlan(ctx, create)
	check(err)
	other, err := guests.CreateGuestPlan(ctx, create)
	check(err)
	if first.Plan.FamilyId == other.Plan.FamilyId || first.Credential == other.Credential || !first.Plan.Example || first.Plan.IdleSeconds != 3600 {
		t.Fatal("invalid lifecycle")
	}
	_, err = guests.CreateGuestPlan(ctx, create)
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("capacity: %v", err)
	}
	access := func(c *pb.CreateGuestPlanResponse) context.Context {
		return metadata.AppendToOutgoingContext(ctx, "x-guest-token", c.Credential, "x-guest-version", c.Plan.Version)
	}
	a, b := access(first), access(other)
	account := metadata.AppendToOutgoingContext(ctx, "x-session-token", "fixture-token")
	refresh := func() {
		t.Helper()
		first.Plan, err = guests.ResolveGuestPlan(a, &pb.ResolveGuestPlanRequest{})
		check(err)
		a = access(first)
	}
	id := first.Plan.FamilyId
	list := &pb.ListPersonProfilesByFamilyRequest{FamilyId: id, ViewerUserId: string(f.owner.ID)}
	rows, err := persons.ListPersonProfilesByFamily(a, list)
	check(err)
	var credentialStoredSafely bool
	check(f.pool.QueryRow(ctx, `SELECT token_hash=$2 FROM guest_plans WHERE family_id=$1`, id, security.HashToken(first.Credential)).Scan(&credentialStoredSafely))
	if !credentialStoredSafely {
		t.Fatal("credential hash mismatch")
	}
	if len(rows.People) != 1 {
		t.Fatal("example profile")
	}
	snap, err := pb.NewDashboardServiceClient(conn).GetHouseholdDashboard(a, &pb.GetHouseholdDashboardRequest{FamilyId: id})
	check(err)
	if snap.Income.CurrentGrossIncomeCents != 520000 {
		t.Fatal("missing guest income")
	}
	options, err := homes.ListHousingOptions(a, &pb.ListHousingOptionsRequest{FamilyId: id})
	check(err)
	if len(options.HousingOptions) != 2 {
		t.Fatal("example homes")
	}
	home := options.HousingOptions[0].Id
	_, err = homes.CreateHousingOption(b, &pb.HousingOption{FamilyId: other.Plan.FamilyId, Name: "Swapped", HousingType: "bto", LoanType: "hdb", DiaIncomeOverrides: []*pb.HousingDIAIncomeOverride{{PersonId: rows.People[0].Id}}})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("accepted foreign override: %v", err)
	}
	_, err = persons.CreatePersonProfile(a, &pb.PersonProfile{FamilyId: id, LinkedUserId: string(f.owner.ID), Name: "Link", RelationshipLabel: "occupant", EmploymentStatus: "full_time_employee"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("guest linked an account: %v", err)
	}
	for _, otherCtx := range []context.Context{ctx, b, account, metadata.AppendToOutgoingContext(a, "x-session-token", "fixture-token")} {
		if _, err = persons.ListPersonProfilesByFamily(otherCtx, list); err == nil {
			t.Fatal("cross-plan list")
		}
		if _, err = persons.GetPersonProfile(otherCtx, &pb.GetPersonProfileRequest{PersonId: rows.People[0].Id, ViewerUserId: id}); err == nil {
			t.Fatal("cross-plan profile")
		}
		if _, err = homes.UpdateHousingNotes(otherCtx, &pb.UpdateHousingNotesRequest{HousingId: home, Notes: "swapped"}); err == nil {
			t.Fatal("cross-plan notes")
		}
	}
	if _, err = pb.NewAuthServiceClient(conn).ListUsers(a, &pb.ListUsersRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatal("guest admin access")
	}
	if _, err = persons.ListPersonProfilesByFamily(a, &pb.ListPersonProfilesByFamilyRequest{FamilyId: string(f.family.ID)}); err == nil {
		t.Fatal("guest read account")
	}
	_, err = persons.ListPersonProfilesByFamily(account, &pb.ListPersonProfilesByFamilyRequest{FamilyId: string(f.family.ID)})
	check(err)
	// Competing submissions from the same revision can commit only once.
	writes := make(chan error, 2)
	for range 2 {
		go func(tab context.Context) {
			_, e := homes.UpdateHousingNotes(tab, &pb.UpdateHousingNotesRequest{HousingId: home, Notes: "race"})
			writes <- e
		}(a)
	}
	firstCode, secondCode := status.Code(<-writes), status.Code(<-writes)
	if firstCode == codes.Aborted {
		firstCode, secondCode = secondCode, firstCode
	}
	if firstCode != codes.OK || secondCode != codes.Aborted {
		t.Fatalf("concurrent writes: %v, %v", firstCode, secondCode)
	}
	refresh()
	oldTab := a
	profile := rows.People[0]
	profile.GrossMonthlyIncomeCents++
	_, err = persons.UpdatePersonProfile(a, profile)
	check(err)
	refresh()
	_, err = persons.UpdatePersonProfile(oldTab, profile)
	if status.Code(err) != codes.Aborted {
		t.Fatalf("stale edit: %v", err)
	}
	history, err := persons.ListIncomeHistoryByFamily(a, &pb.ListIncomeHistoryByFamilyRequest{FamilyId: id})
	check(err)
	if len(history.Entries) != 2 {
		t.Fatal("missing history")
	}
	group, err := homes.CreateHousingGroup(a, &pb.HousingGroup{FamilyId: id, Name: "Shortlist"})
	check(err)
	refresh()
	_, err = homes.AssignHousingOptionGroup(a, &pb.AssignHousingOptionGroupRequest{HousingId: home, HousingGroupId: group.Id})
	check(err)
	refresh()
	_, err = homes.BulkUpdateHousingGroupVisibility(a, &pb.BulkUpdateHousingGroupVisibilityRequest{HousingGroupId: group.Id})
	check(err)
	refresh()
	_, err = homes.UpdateHousingNotes(a, &pb.UpdateHousingNotesRequest{HousingId: home, Notes: "private"})
	check(err)
	refresh()
	criterion, err := homes.SaveHousingCriterion(a, &pb.HousingCriterion{FamilyId: id, Name: "View"})
	check(err)
	refresh()
	answer := &pb.HousingAnswer{HousingId: home, CriterionId: criterion.Id, State: "pending", Notes: "visit"}
	if _, err = homes.SaveHousingAnswer(b, answer); err == nil {
		t.Fatal("cross-plan evaluation")
	}
	_, err = homes.SaveHousingAnswer(a, answer)
	check(err)
	refresh()
	evaluation, err := homes.GetHousingEvaluation(a, &pb.GetHousingOptionRequest{HousingId: home})
	check(err)
	if len(evaluation.Answers) != 1 {
		t.Fatal("missing evaluation")
	}
	_, err = guests.ClearGuestPlan(oldTab, &pb.ClearGuestPlanRequest{})
	if status.Code(err) != codes.Aborted {
		t.Fatal("stale clear")
	}
	_, err = guests.ClearGuestPlan(a, &pb.ClearGuestPlanRequest{})
	check(err)
	_, err = persons.ListPersonProfilesByFamily(a, list)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatal("cleared credential still usable")
	}
	for _, table := range []string{"guest_plans", "person_income_history", "person_profiles", "housing_options", "housing_groups", "housing_checklist_criteria", "housing_checklist_answers"} {
		var count int
		check(f.pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE family_id=$1", id).Scan(&count))
		if count != 0 {
			t.Fatal("clear left records in", table)
		}
	}
	third, err := guests.CreateGuestPlan(ctx, create)
	check(err)
	resourceExec(t, f, `UPDATE guest_plans SET expires_at=now()+interval '5 seconds',absolute_expires_at=now()+interval '10 seconds'`)
	plan, err := guests.ResolveGuestPlan(b, &pb.ResolveGuestPlanRequest{})
	check(err)
	if plan.ExpiresUnix != plan.AbsoluteExpiresUnix {
		t.Fatal("absolute deadline extended")
	}
	resourceExec(t, f, `UPDATE guest_plans SET expires_at=now()-interval '1 second'`)
	resourceExec(t, f, `UPDATE guest_plans SET absolute_expires_at=expires_at WHERE family_id=$1`, third.Plan.FamilyId)
	for _, expired := range []context.Context{b, access(third)} {
		_, err = guests.ResolveGuestPlan(expired, &pb.ResolveGuestPlanRequest{})
		if status.Code(err) != codes.Unauthenticated {
			t.Fatal("expired credential accepted")
		}
	}
	for _, want := range []int64{1, 1, 0} {
		n, err := store.CleanupGuests(ctx, 1)
		check(err)
		if n != want {
			t.Fatalf("cleanup deleted %d, want %d", n, want)
		}
	}
	var intact bool
	check(f.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM users)=1 AND (SELECT count(*) FROM family_members)=1 AND (SELECT count(*) FROM families)=1`).Scan(&intact))
	if !intact {
		t.Fatal("unexpected account, membership or orphan container")
	}
	existing, err := persons.ListPersonProfilesByFamily(account, &pb.ListPersonProfilesByFamilyRequest{FamilyId: string(f.family.ID)})
	check(err)
	if len(existing.People) != 1 || existing.People[0].Name != "Existing" {
		t.Fatal("account data changed")
	}
}
