package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillUpdateSourcesReflectInstalledProvenance(t *testing.T) {
	for _, mode := range []string{"local", "homepage", "unrelated-checkout", "checkout", "case-insensitive-origin", "ssh-origin", "inferred-origin", "wrapper"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			s := integrationFixture(t)
			skillRoot := t.TempDir()
			metadata := ""
			wantSource := "local"
			wantLocal := skillRoot
			if mode != "local" {
				metadata = "github_url: https://github.com/fixture/upstream\n"
			}
			if mode == "unrelated-checkout" || mode == "checkout" || mode == "case-insensitive-origin" || mode == "ssh-origin" || mode == "inferred-origin" || mode == "wrapper" {
				remote, url := gitFixture(t)
				checkout := filepath.Join(t.TempDir(), "checkout")
				mustGit(t, "", "clone", "--", remote, checkout)
				mustGit(t, checkout, "remote", "set-url", "origin", url)
				if mode == "wrapper" {
					metadata = "github_url: " + url + "\nlocal_path: " + filepath.ToSlash(checkout) + "\n"
				} else {
					skillRoot = filepath.Join(checkout, "skills", "one")
					if mode == "checkout" || mode == "case-insensitive-origin" {
						metadata = "github_url: " + url + "\n"
						if mode == "case-insensitive-origin" {
							metadata = strings.ReplaceAll(metadata, "fixture/integration", "Fixture/Integration")
						}
					} else if mode == "ssh-origin" {
						metadata = "github_url: git@github.com:fixture/integration.git\n"
					} else if mode == "inferred-origin" {
						metadata = ""
					}
				}
				wantLocal = skillRoot
				if mode != "unrelated-checkout" {
					wantSource, wantLocal = "git", checkout
				}
			}
			writeFixture(t, skillRoot, "SKILL.md", "---\nname: update-source-fixture\n"+metadata+"---\nlocal adapter body")
			s.config.SkillPaths = []string{skillRoot}
			if err := s.a.ConfigureSkills(s.config.SkillPaths); err != nil {
				t.Fatal(err)
			}
			response := request(t, s.Handler(), "GET", "/api/skills", nil, 200)
			var catalog []skillSource
			if err := json.Unmarshal(response.Body.Bytes(), &catalog); err != nil {
				t.Fatal(err)
			}
			var actual skillSource
			for _, skill := range catalog {
				if skill.Name == "update-source-fixture" {
					actual = skill
				}
			}
			if actual.UpdateSource != wantSource || !samePath(actual.LocalPath, wantLocal) {
				t.Fatalf("source=%+v; want update_source=%s local_path=%s", actual, wantSource, wantLocal)
			}
			if mode == "ssh-origin" {
				if actual.GitHubURL != "git@github.com:fixture/integration.git" {
					t.Fatalf("display source changed: %+v", actual)
				}
				entry, err := s.findIntegration(integrationRequest{Kind: "skill", Name: actual.Name})
				if err != nil || entry.GitHubURL != "https://github.com/fixture/integration" {
					t.Fatalf("SSH source not resolved for HTTPS update: %+v %v", entry, err)
				}
				request(t, s.Handler(), "POST", "/api/integrations/check", integrationRequest{Kind: "skill", Name: actual.Name}, 200)
			}
			if wantSource == "local" {
				previous, revision := s.a, s.config.Revision
				for _, op := range []string{"check", "update"} {
					result := request(t, s.Handler(), "POST", "/api/integrations/"+op, integrationRequest{Kind: "skill", Name: actual.Name}, 400)
					if !strings.Contains(result.Body.String(), "not an installed Git update source") {
						t.Fatal(result.Body.String())
					}
				}
				if s.a != previous || s.config.Revision != revision || len(s.config.Integrations) != 0 || s.configuring {
					t.Fatal("local source lookup changed configuration or Agent")
				}
				if body, err := s.a.ReadSkill(actual.Name); err != nil || !strings.Contains(body, "local adapter body") {
					t.Fatalf("adapter replaced or unreadable: %s %v", body, err)
				}
			}
		})
	}
}

func TestManagedSkillMissingCheckoutRetainsSourceIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, url := gitFixture(t)
	s := integrationFixture(t)
	entry := importFixture(t, s, url)
	if skills := s.skillsWithSources(); len(skills) != 1 || skills[0].UpdateSource != "git" {
		t.Fatalf("managed checkout not updateable: %+v", skills)
	}
	if err := os.RemoveAll(filepath.Join(entry.LocalPath, ".git")); err != nil {
		t.Fatal(err)
	}
	skills := s.skillsWithSources()
	if len(skills) != 1 || skills[0].UpdateSource != "missing_checkout" || skills[0].IntegrationID != entry.ID || skills[0].GitHubURL != url {
		t.Fatalf("missing checkout became local or lost provenance: %+v", skills)
	}
	response := request(t, s.Handler(), "POST", "/api/integrations/check", integrationRequest{Kind: "skill", Name: skills[0].Name}, 409)
	if strings.Contains(response.Body.String(), "up_to_date") || !strings.Contains(response.Body.String(), "git rev-parse") {
		t.Fatalf("missing checkout reported as a successful check: %s", response.Body.String())
	}
	if body, err := s.a.ReadSkill(skills[0].Name); err != nil || !strings.Contains(body, "old body") {
		t.Fatalf("missing Git metadata made installed Skill unreadable: %s %v", body, err)
	}
}

func TestMissingManagedCheckoutDoesNotUseParentRepository(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, url := gitFixture(t)
	s := integrationFixture(t)
	entry := importFixture(t, s, url)
	if err := os.RemoveAll(filepath.Join(entry.LocalPath, ".git")); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(entry.LocalPath)
	mustGit(t, parent, "init", "-b", "main")
	mustGit(t, parent, "config", "user.name", "Trace Test")
	mustGit(t, parent, "config", "user.email", "trace@example.test")
	writeFixture(t, parent, "parent.txt", "unrelated parent repository")
	mustGit(t, parent, "add", "parent.txt")
	mustGit(t, parent, "commit", "-m", "parent repository")
	head := mustGit(t, parent, "rev-parse", "HEAD")
	writeFixture(t, parent, ".git/FETCH_HEAD", "parent fetch must remain unchanged")
	if skills := s.skillsWithSources(); len(skills) != 1 || skills[0].UpdateSource != "missing_checkout" {
		t.Fatalf("parent Git root was accepted as installed checkout: %+v", skills)
	}
	for _, in := range []integrationRequest{{ID: entry.ID}, {Kind: "skill", Name: "fixture-skill"}} {
		for _, op := range []string{"check", "update"} {
			response := request(t, s.Handler(), "POST", "/api/integrations/"+op, in, 409)
			if !strings.Contains(response.Body.String(), "different Git worktree root") {
				t.Fatal(response.Body.String())
			}
		}
	}
	fetch, err := os.ReadFile(filepath.Join(parent, ".git", "FETCH_HEAD"))
	if err != nil || string(fetch) != "parent fetch must remain unchanged" || mustGit(t, parent, "rev-parse", "HEAD") != head {
		t.Fatalf("parent repository changed: %s %v", fetch, err)
	}
}

func TestManagedCheckoutThroughSymlinkParent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, url := gitFixture(t)
	s := integrationFixture(t)
	entry := importFixture(t, s, url)
	alias := filepath.Join(t.TempDir(), "checkout-parent")
	if err := os.Symlink(filepath.Dir(entry.LocalPath), alias); err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(entry.LocalPath, entry.SkillPath)
	if err != nil {
		t.Fatal(err)
	}
	entry.LocalPath = filepath.Join(alias, filepath.Base(entry.LocalPath))
	entry.SkillPath = filepath.Join(entry.LocalPath, relative)
	s.config.Integrations[0] = entry
	s.config.SkillPaths = []string{entry.SkillPath}
	if err := s.a.ConfigureSkills(s.config.SkillPaths); err != nil {
		t.Fatal(err)
	}
	if skills := s.skillsWithSources(); len(skills) != 1 || skills[0].UpdateSource != "git" || skills[0].IntegrationID != entry.ID {
		t.Fatalf("symlink parent lost managed checkout identity: %+v", skills)
	}
	for _, in := range []integrationRequest{{ID: entry.ID}, {Kind: "skill", Name: "fixture-skill"}} {
		response := request(t, s.Handler(), "POST", "/api/integrations/check", in, 200)
		if !strings.Contains(response.Body.String(), "up_to_date") {
			t.Fatal(response.Body.String())
		}
	}
}

func TestManagedSkillSourceChecksCheckoutOncePerRequest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	remote, url := gitFixture(t)
	writeFixture(t, remote, "skills/two/SKILL.md", "---\nname: second-skill\n---\nsecond body")
	mustGit(t, remote, "add", ".")
	mustGit(t, remote, "commit", "-m", "second skill")
	s := integrationFixture(t)
	importFixture(t, s, url)
	marker := filepath.Join(t.TempDir(), "root-checks")
	t.Setenv("TRACE_SKILL_SOURCE_ROOT_CHECKS", marker)
	integrationSourceGitFault(t, `if [ "$1" = rev-parse ] && [ "$2" = --show-toplevel ]; then echo check >> "$TRACE_SKILL_SOURCE_ROOT_CHECKS"; fi`)
	for range 2 {
		skills := s.skillsWithSources()
		if len(skills) != 2 || skills[0].UpdateSource != "git" || skills[1].UpdateSource != "git" {
			t.Fatalf("managed Skills lost shared checkout: %+v", skills)
		}
	}
	checks, err := os.ReadFile(marker)
	if err != nil || strings.Count(string(checks), "check\n") != 2 {
		t.Fatalf("expected one fresh Git root lookup per request, not per Skill: %s %v", checks, err)
	}
}
