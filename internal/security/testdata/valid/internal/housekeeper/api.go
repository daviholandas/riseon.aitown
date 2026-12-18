package housekeeper

// Defect is the subset of the defect API's view the scheduler reads.
type Defect struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Fingerprint string `json:"fingerprint"`
	Attempts    int    `json:"attempts"`
	AttemptCap  int    `json:"attempt_cap"`
}
