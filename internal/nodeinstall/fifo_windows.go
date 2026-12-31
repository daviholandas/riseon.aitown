package nodeinstall

import "errors"

// Ansible does not run on Windows, so the installer needs Linux, macOS or WSL.
func mkfifo(string) error {
	return errors.New("aitown node install needs Linux, macOS or WSL: Ansible does not run on Windows")
}
