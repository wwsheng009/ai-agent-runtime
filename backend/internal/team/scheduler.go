package team

// Scheduler selects Run workers for ready tasks.
type Scheduler interface {
	Select(workers []RunWorker, tasks []Task) []Assignment
}

// RoundRobinScheduler assigns tasks to workers in round-robin order.
type RoundRobinScheduler struct {
	next int
}

// Select returns assignments for the provided tasks.
func (s *RoundRobinScheduler) Select(workers []RunWorker, tasks []Task) []Assignment {
	if len(workers) == 0 || len(tasks) == 0 {
		return nil
	}
	assignments := make([]Assignment, 0, len(tasks))
	index := s.next
	for _, task := range tasks {
		worker := workers[index%len(workers)]
		assignments = append(assignments, Assignment{Task: task, Worker: worker})
		index++
	}
	s.next = index % len(workers)
	return assignments
}
