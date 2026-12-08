package route

import (
	"context"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/swagger"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"api-students/app/service"
	"api-students/helper"
	"api-students/middleware"
)

type Dependencies struct {
	Pool                *pgxpool.Pool
	Mongo               *mongo.Client
	JWT                 *helper.JWTManager
	Permissions         *helper.PermissionSet
	StudentService      *service.StudentService
	AuthService         *service.AuthService
	CourseService       *service.CourseService
	SupervisorService   *service.SupervisorService
	PortfolioService    *service.PortfolioService
	ReviewService       *service.ReviewService
	NotificationService *service.NotificationService
	EnableSwagger       bool
}

func Register(app *fiber.App, deps Dependencies) {
	if deps.EnableSwagger {
		app.Get("/swagger/*", swagger.HandlerDefault)
	}

	api := app.Group("/api/v1")

	api.Get("/health", healthCheck(deps.Pool, deps.Mongo))

	perms := deps.Permissions

	if deps.AuthService != nil {
		auth := api.Group("/auth", middleware.RequireJSON)
		auth.Post("/register", deps.AuthService.Register)
		auth.Post("/login", middleware.LoginRateLimiter(), deps.AuthService.Login)
		auth.Post("/refresh", deps.AuthService.Refresh)
		auth.Post("/logout", deps.AuthService.Logout)
		auth.Get("/me", middleware.RequireAuth(deps.JWT), deps.AuthService.Me)
	}

	if deps.StudentService != nil {
		users := api.Group("/students",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))

		users.Get("/", middleware.RequirePermission(perms, "student:list"), deps.StudentService.List)
		users.Post("/", middleware.RequirePermission(perms, "student:create"), deps.StudentService.Create)
		users.Patch("/:id/role", middleware.RequirePermission(perms, "role:assign"), deps.StudentService.AssignRole)
		users.Delete("/:id", middleware.RequirePermission(perms, "student:delete"), deps.StudentService.Delete)

		users.Get("/:id", deps.StudentService.Get)
		users.Put("/:id", deps.StudentService.Replace)
		users.Patch("/:id", deps.StudentService.Patch)
	}

	courses := api.Group("/courses",
		middleware.RequireJSON,
		middleware.RequireAuth(deps.JWT))

	if deps.CourseService != nil {
		courses.Get("/", deps.CourseService.List)
		courses.Get("/mine", deps.CourseService.Mine)
		courses.Get("/:id", deps.CourseService.Get)
		courses.Post("/:id/enroll", deps.CourseService.Enroll)
		courses.Delete("/:id/enroll", deps.CourseService.Drop)
		courses.Patch("/:id", middleware.RequirePermission(perms, "course:manage"), deps.CourseService.UpdateQuota)

		enrollments := api.Group("/enrollments",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))

		enrollments.Post("/swap", deps.CourseService.Swap)
	}

	if deps.SupervisorService != nil {
		supervisors := api.Group("/supervisors",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))

		supervisors.Get("/", deps.SupervisorService.List)
		supervisors.Get("/:id", deps.SupervisorService.Get)
		supervisors.Post("/:id/assign", middleware.RequirePermission(perms, "supervision:manage"), deps.SupervisorService.Assign)
		supervisors.Patch("/:id", middleware.RequirePermission(perms, "supervision:manage"), deps.SupervisorService.UpdateQuota)

		supervisions := api.Group("/supervisions",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))

		supervisions.Post("/switch", middleware.RequirePermission(perms, "supervision:manage"), deps.SupervisorService.Switch)
	}

	if deps.PortfolioService != nil {
		studentPortfolios := api.Group("/students/:id/portfolio",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))

		studentPortfolios.Get("", deps.PortfolioService.Get)
		studentPortfolios.Get("/", deps.PortfolioService.Get)
		studentPortfolios.Put("", deps.PortfolioService.Upsert)
		studentPortfolios.Put("/", deps.PortfolioService.Upsert)
		studentPortfolios.Post("/projects", deps.PortfolioService.AddProject)
		studentPortfolios.Delete("/projects/:projectId", deps.PortfolioService.DeleteProject)

		api.Get("/portfolios/stats/technologies", deps.PortfolioService.TopTechnologies)
	}

	if deps.NotificationService != nil {
		notifications := api.Group("/notifications",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))
		notifications.Get("/mine", deps.NotificationService.Mine)

		admin := api.Group("/admin",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))
		admin.Get("/queue", middleware.RequirePermission(perms, "queue:monitor"), deps.NotificationService.Monitor)
	}

	if deps.ReviewService != nil {
		courses.Get("/:id/reviews", deps.ReviewService.ListByCourse)
		courses.Get("/:id/reviews/summary", deps.ReviewService.Summary)
		courses.Post("/:id/reviews", deps.ReviewService.Create)

		reviews := api.Group("/reviews",
			middleware.RequireJSON,
			middleware.RequireAuth(deps.JWT))
		reviews.Get("/:id", deps.ReviewService.Get)
		reviews.Patch("/:id", deps.ReviewService.Update)
		reviews.Delete("/:id", deps.ReviewService.Delete)
		reviews.Post("/:id/replies", deps.ReviewService.Reply)
		reviews.Post("/:id/helpful", deps.ReviewService.MarkHelpful)
	}
}

func healthCheck(pool *pgxpool.Pool, mongoClient *mongo.Client) fiber.Handler {
	return func(c *fiber.Ctx) error {
		ctx, cancel := context.WithTimeout(c.UserContext(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			return helper.ServiceUnavailable("PostgreSQL tidak dapat dihubungi", err)
		}
		if mongoClient != nil {
			if err := mongoClient.Ping(ctx, nil); err != nil {
				return helper.ServiceUnavailable("MongoDB tidak dapat dihubungi", err)
			}
		}
		return helper.Success(c, fiber.StatusOK, "server, PostgreSQL, dan MongoDB berjalan", nil)
	}
}
