package main

import (
	"context"
	"strings"
	"testing"

	cli "github.com/urfave/cli/v3"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
)

const testFrontendFlag = "--frontend"

func TestFrontendFlag(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want conversion.FrontendMode
		err  string
	}{
		{name: "default", want: conversion.FrontendAuto},
		{name: "auto", args: []string{testFrontendFlag, "auto"}, want: conversion.FrontendAuto},
		{name: "public", args: []string{testFrontendFlag, "public"}, want: conversion.FrontendPublic},
		{name: "private", args: []string{"--frontend=private"}, want: conversion.FrontendPrivate},
		{name: "private BYO frontend", args: []string{testFrontendFlag, "private", "--byo-frontend-name", "private-fe"}, want: conversion.FrontendPrivate},
		{name: "invalid", args: []string{testFrontendFlag, "internal"}, err: "invalid --frontend value \"internal\""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got options
			command := &cli.Command{
				Name:  "files",
				Flags: newSharedFlags(),
				Action: func(_ context.Context, c *cli.Command) error {
					var err error
					got, err = setup(c)
					return err
				},
			}
			args := append([]string{"files", "--managed-subnet-id", "subnet"}, tt.args...)
			err := command.Run(t.Context(), args)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("expected error %q, got %v", tt.err, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Migration.Conversion.Frontend != tt.want {
				t.Fatalf("expected frontend %q, got %q", tt.want, got.Migration.Conversion.Frontend)
			}
		})
	}
}
