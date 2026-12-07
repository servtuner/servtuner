package aggregate

import "math"

// MeanBatches is how many contiguous batches a stage's requests are cut into
// for an interval from batch means: enough degrees of freedom (19) for a
// Student t interval. A batch spans as many neighbours as the stage has
// requests to spare, from minPerBatch up: the more requests, the less queueing
// correlates one batch's mean with the next.
const MeanBatches = 20

// minPerBatch is the fewest items a batch may hold, so each batch mean
// averages over more than one request.
const minPerBatch = 2

// MinBatchedItems is the fewest items Batches cuts: minPerBatch in each batch.
const MinBatchedItems = MeanBatches * minPerBatch

// Batches cuts items, in schedule order, into MeanBatches contiguous batches
// as equal as the count allows, for an interval from batch means. Requests in
// a stage share the server's queues, so neighbouring requests move together
// and an interval that takes them as independent is too narrow; the means of
// long enough contiguous batches are close to independent. Nil under
// MinBatchedItems items.
func Batches[T any](items []T) [][]T {
	count := len(items)
	if count < MinBatchedItems {
		return nil
	}
	batches := make([][]T, MeanBatches)
	for batch := range batches {
		batches[batch] = items[batch*count/MeanBatches : (batch+1)*count/MeanBatches]
	}
	return batches
}

// THalfWidth is the half-width of the Student t 95% interval of the mean of
// values, taken as independent: batch means, or one value a run. It needs two
// values or more.
func THalfWidth(values []float64) float64 {
	return StudentT975(len(values)-1) * StandardDeviation(values, Mean(values)) / math.Sqrt(float64(len(values)))
}

// StandardDeviation is the sample standard deviation of values around their
// mean; it needs two values or more.
func StandardDeviation(values []float64, mean float64) float64 {
	var sum float64
	for _, v := range values {
		sum += (v - mean) * (v - mean)
	}
	return math.Sqrt(sum / float64(len(values)-1))
}

// tTable holds the 97.5th percentile of Student's t for 1 to 30 degrees of
// freedom; beyond that the normal 1.96 is within 2%.
var tTable = []float64{
	12.706, 4.303, 3.182, 2.776, 2.571, 2.447, 2.365, 2.306, 2.262, 2.228,
	2.201, 2.179, 2.160, 2.145, 2.131, 2.120, 2.110, 2.101, 2.093, 2.086,
	2.080, 2.074, 2.069, 2.064, 2.060, 2.056, 2.052, 2.048, 2.045, 2.042,
}

// StudentT975 is the 97.5th percentile of Student's t at degreesOfFreedom (1 or more).
func StudentT975(degreesOfFreedom int) float64 {
	if degreesOfFreedom <= len(tTable) {
		return tTable[degreesOfFreedom-1]
	}
	return 1.96
}
