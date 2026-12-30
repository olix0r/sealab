package service_test

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os/signal"
	"syscall"

	"tangled.org/olix0r.net/sealab/service"
)

type greetInput struct {
	Name string `json:"name" jsonschema:"whom to greet"`
}

type greetOutput struct {
	Greeting string `json:"greeting" jsonschema:"the greeting"`
}

func greet(_ context.Context, in greetInput) (greetOutput, error) {
	if in.Name == "" {
		return greetOutput{}, service.Errorf(service.InvalidArgument, "name is empty")
	}
	return greetOutput{Greeting: "hello, " + in.Name}, nil
}

// greeter returns the service name, with the one endpoint Greet.
func greeter(name string) service.Service {
	return service.Service{
		Name:        name,
		Description: "Greets.",
		Endpoints: []service.Endpoint{{
			Name:        "Greet",
			Description: "Gives a greeting for a name. invalid_argument: the name is empty.",
			Examples:    []service.Example{{Input: `{"name":"world"}`, Output: `{"greeting":"hello, world"}`}},
			Call:        service.Typed(greet),
		}},
	}
}

// The least program that serves a name. A task of a daemon runs it with
// --name NAME.
func Example() {
	name := flag.String("name", "", "the name to serve")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	srv := &http.Server{Handler: service.Handler(greeter(*name))}
	if err := service.ServeNamed(ctx, *name, srv); err != nil {
		log.Fatal(err)
	}
}
