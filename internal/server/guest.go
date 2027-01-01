package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/OurNeZt/ournezt-core/internal/domain"
	pb "github.com/OurNeZt/ournezt-core/internal/gen/proto/ournezt/v1"
	"github.com/OurNeZt/ournezt-core/internal/platform/apperror"
	"github.com/OurNeZt/ournezt-core/internal/platform/security"
	"github.com/OurNeZt/ournezt-core/internal/repository"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type GuestServer struct {
	pb.UnimplementedGuestServiceServer
	Store   repository.Guests
	Policy  repository.GuestPolicy
	People  PersonServer
	Housing HousingServer
}

type guestActorKey struct{}

func guestStatus(err error) error {
	if errors.Is(err, repository.ErrStaleGuest) {
		return status.Error(codes.Aborted, repository.ErrStaleGuest.Error())
	}
	return toStatusError(err)
}

func guestMetadata(ctx context.Context) (hash, version string, err error) {
	md, _ := metadata.FromIncomingContext(ctx)
	tokens, versions := md.Get("x-guest-token"), md.Get("x-guest-version")
	if len(tokens) != 1 || len(tokens[0]) != 43 || len(versions) > 1 || len(md.Get(sessionTokenHeader))+len(md.Get(authorizationHeader)) != 0 {
		return "", "", apperror.ErrUnauthenticated
	}
	if len(versions) == 1 {
		version = versions[0]
	}
	return security.HashToken(tokens[0]), version, nil
}

func guestProto(p repository.GuestPlan) *pb.GuestPlan {
	return &pb.GuestPlan{
		FamilyId:            p.FamilyID,
		Version:             p.Version,
		Example:             p.Example,
		ExpiresUnix:         p.Expires.Unix(),
		AbsoluteExpiresUnix: p.Absolute.Unix(),
		IdleSeconds:         p.IdleSeconds,
	}
}

func (s GuestServer) CreateGuestPlan(ctx context.Context, req *pb.CreateGuestPlanRequest) (*pb.CreateGuestPlanResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if len(md.Get("x-guest-token")) != 0 || sessionTokenFromContext(ctx) != "" {
		return nil, toStatusError(apperror.ErrForbidden)
	}
	person := req.GetPerson()
	if req.GetExample() {
		person = &pb.PersonProfile{
			Name:                    "Alex",
			Age:                     30,
			RelationshipLabel:       "self",
			EmploymentStatus:        "full_time_employee",
			GrossMonthlyIncomeCents: 520000,
			MonthlyExpensesCents:    180000,
			CashSavingsCents:        4500000,
			CpfOaCents:              6000000,
		}
	}
	if person == nil || person.GetLinkedUserId() != "" || person.GetFamilyId() != "" || person.GetId() != "" {
		return nil, toStatusError(apperror.ErrInvalidArgument)
	}
	token, err := security.NewSessionToken(32)
	if err != nil {
		return nil, toStatusError(err)
	}
	p, err := s.Store.CreateGuest(ctx, security.HashToken(token), req.GetExample(), s.Policy, func(ctx context.Context, p repository.GuestPlan) error {
		ctx = context.WithValue(ctx, guestActorKey{}, domain.ID(p.FamilyID))
		initial := proto.Clone(person).(*pb.PersonProfile)
		initial.FamilyId = p.FamilyID
		if _, err := s.People.CreatePersonProfile(ctx, initial); err != nil {
			return err
		}
		if p.Example {
			for i, name := range []string{"Maple Court", "Fern Grove"} {
				_, err := s.Housing.CreateHousingOption(ctx, &pb.HousingOption{
					FamilyId:                  p.FamilyID,
					Name:                      name,
					HousingType:               "resale_hdb",
					UnitType:                  "4-room",
					ExpectedKeyCollectionDate: time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02"),
					LoanAmountCents:           25000000 + int64(i)*2500000,
					LoanType:                  "hdb",
					PurchasePriceCents:        40000000 + int64(i)*5000000,
					InterestRateBps:           260,
					LoanTenureMonths:          300,
					MonthlyMaintenanceCents:   9000,
					VisibleOnDashboard:        proto.Bool(true),
				})
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, guestStatus(err)
	}
	return &pb.CreateGuestPlanResponse{Credential: token, Plan: guestProto(p)}, nil
}

func (s GuestServer) ResolveGuestPlan(ctx context.Context, _ *pb.ResolveGuestPlanRequest) (*pb.GuestPlan, error) {
	hash, _, err := guestMetadata(ctx)
	if err != nil {
		return nil, toStatusError(err)
	}
	p, err := s.Store.WithGuest(ctx, hash, "", repository.GuestResolve, nil)
	if err != nil {
		return nil, guestStatus(err)
	}
	return guestProto(p), nil
}

func (s GuestServer) ClearGuestPlan(ctx context.Context, _ *pb.ClearGuestPlanRequest) (*pb.ClearGuestPlanResponse, error) {
	hash, version, err := guestMetadata(ctx)
	if err != nil {
		return nil, toStatusError(err)
	}
	_, err = s.Store.WithGuest(ctx, hash, version, repository.GuestClear, nil)
	if err != nil {
		return nil, guestStatus(err)
	}
	return &pb.ClearGuestPlanResponse{}, nil
}

// Guest credentials are accepted only on the planning services. Account,
// membership, invitation and administrator handlers never see a guest actor.
func GuestInterceptor(store repository.Guests) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		service, method, _ := strings.Cut(strings.TrimPrefix(info.FullMethod, "/"), "/")
		if len(md.Get("x-guest-token")) == 0 || service == "ournezt.v1.GuestService" {
			return next(ctx, req)
		}
		switch service {
		case "ournezt.v1.PersonService", "ournezt.v1.HousingService", "ournezt.v1.DashboardService", "ournezt.v1.IncomeService", "ournezt.v1.CPFService":
		default:
			return nil, toStatusError(apperror.ErrForbidden)
		}
		hash, version, err := guestMetadata(ctx)
		if err != nil {
			return nil, toStatusError(err)
		}
		action := repository.GuestWrite
		for _, prefix := range []string{"Get", "List", "Calculate", "Estimate"} {
			if strings.HasPrefix(method, prefix) {
				action = repository.GuestRead
				break
			}
		}
		var result any
		_, err = store.WithGuest(ctx, hash, version, action, func(ctx context.Context, p repository.GuestPlan) error {
			if scoped, ok := req.(interface{ GetFamilyId() string }); ok && scoped.GetFamilyId() != "" && scoped.GetFamilyId() != p.FamilyID {
				return apperror.ErrForbidden
			}
			if person, ok := req.(*pb.PersonProfile); ok && person.GetLinkedUserId() != "" {
				return apperror.ErrForbidden
			}
			var callErr error
			result, callErr = next(context.WithValue(ctx, guestActorKey{}, domain.ID(p.FamilyID)), req)
			return callErr
		})
		if err != nil {
			return nil, guestStatus(err)
		}
		return result, nil
	}
}
