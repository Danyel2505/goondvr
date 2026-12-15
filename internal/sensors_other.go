//go:build !windows

package internal

func readSensors() (sensorSample, error) { return sensorSample{}, errNoSensors }
