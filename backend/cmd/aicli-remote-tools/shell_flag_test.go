package main

import "testing"

func TestServeFlagsAcceptShellOverride(t *testing.T) {
	flags := &serveFlags{}
	fs := newFlagSet("serve", flags)
	if err := fs.Parse([]string{"--shell", "pwsh"}); err != nil {
		t.Fatalf("parse --shell: %v", err)
	}
	if flags.shell != "pwsh" {
		t.Fatalf("shell flag = %q, want pwsh", flags.shell)
	}
}

func TestServeFlagsAcceptDisableEnvInheritance(t *testing.T) {
	flags := &serveFlags{}
	fs := newFlagSet("serve", flags)
	if err := fs.Parse([]string{"--disable-env-inheritance"}); err != nil {
		t.Fatalf("parse --disable-env-inheritance: %v", err)
	}
	if !flags.disableEnvInherit {
		t.Fatal("disable-env-inheritance flag was not recorded")
	}
}

func TestServeFlagsAcceptGenerateToken(t *testing.T) {
	flags := &serveFlags{}
	fs := newFlagSet("serve", flags)
	if err := fs.Parse([]string{"--generate-token"}); err != nil {
		t.Fatalf("parse --generate-token: %v", err)
	}
	if !flags.generateToken {
		t.Fatal("--generate-token was not recorded")
	}
}

func TestGenerateTokenFlagIsServeOnly(t *testing.T) {
	for _, name := range []string{"doctor", "tools", "policy"} {
		t.Run(name, func(t *testing.T) {
			flags := &serveFlags{}
			fs := newFlagSet(name, flags)
			if fs.Lookup("generate-token") != nil {
				t.Fatalf("%s unexpectedly exposes --generate-token", name)
			}
		})
	}
}

func TestGenerateTokenRejectsStdio(t *testing.T) {
	if code := runServe([]string{"--stdio", "--generate-token"}); code != 2 {
		t.Fatalf("runServe with --stdio --generate-token = %d, want 2", code)
	}
}
