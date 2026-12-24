package main

import (
	"slices"
	"strings"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

// adoptGroups turns the VM groups of earlier versions into projects, once. Nobody gains or loses access:
// members of the default project join the projects its VMs move to, and a group named like an existing project becomes a tag.
func (a *app) adoptGroups() error {
	groups, found, err := a.store.FormerGroups()
	if err != nil || !found {
		return err
	}
	existing, err := a.allProjects()
	if err != nil {
		return err
	}
	users, err := a.users.list()
	if err != nil {
		return err
	}
	names := slices.DeleteFunc(groups, func(name string) bool {
		return !safeText(name, 48) || name == "." || name == ".." || name == defaultProject ||
			slices.ContainsFunc(existing, func(p projectView) bool { return p.Name == name }) ||
			slices.ContainsFunc(users, func(u userProfile) bool {
				return slices.ContainsFunc(u.Memberships, func(m membership) bool { return m.Project == name })
			})
	})
	if len(names) != 0 {
		err = a.changeMemberships(defaultProject, func(list []membership) []membership {
			index := slices.IndexFunc(list, func(m membership) bool { return m.Project == defaultProject })
			for _, name := range names {
				next := list[index]
				next.Project = name
				list = setMembership(list, next)
			}
			return list
		})
		if err == nil {
			err = a.copyAlertChannels(defaultProject, names)
		}
		if err == nil {
			err = a.projects.update(func(data *projectData) error {
				for _, name := range names {
					data.Projects = append(data.Projects, project{Name: name})
				}
				return nil
			})
		}
	}
	if err == nil {
		err = a.store.MergeGroups(names)
	}
	if err != nil {
		return err
	}
	a.record("시스템", "그룹을 프로젝트로 통합", strings.Join(names, ", "))
	return nil
}

// copyAlertChannels keeps the VMs that leave a project covered by its channels.
func (a *app) copyAlertChannels(from string, projects []string) error {
	return a.alerts.update(func(data *alertData) error {
		for _, channel := range slices.Clone(data.Channels) {
			if channel.Project != from {
				continue
			}
			address, err := a.openAlertURL(channel)
			if err != nil {
				return err
			}
			for _, name := range projects {
				next := alertChannel{Project: name, Name: channel.Name}
				if next.ID, err = infra.RandomToken(16); err != nil {
					return err
				}
				if next.URL, err = a.store.Seal(next.context(), []byte(address)); err != nil {
					return err
				}
				data.Channels = append(data.Channels, next)
			}
		}
		return nil
	})
}
