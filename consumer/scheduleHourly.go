package consumer

import (
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// ScheduleHourly queues the next hour's worth of scheduled tasks for every Domain
func ScheduleHourly(serverFactory ServerFactory) queue.Result {

	const location = "consumer.ScheduleHourly"
	log.Trace().Str("location", location).Msg("Running Hourly Tasks...")

	q := serverFactory.Queue()

	// Hourly tasks for each domain
	for factory := range serverFactory.RangeDomains() {

		// Schedule "PollFollowing-Index" tasks every four hours, starting at 1am.
		if isHour(4, 1) {
			q.NewTask("PollFollowing-Index", mapof.Any{"hostname": factory.Hostname()})
		}

		// Reconcile relay subscriptions every four hours, starting at 2am: re-send Follows whose
		// Accept was lost (buzzrelay sends it once), Undo the unwanted, and age out tag items.
		if isHour(4, 2) {
			q.NewTask(service.TaskRelaySubscriptionSweep, mapof.Any{"hostname": factory.Hostname()})
		}
	}

	return queue.Success()
}
