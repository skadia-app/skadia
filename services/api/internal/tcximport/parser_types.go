package tcximport

import (
	"encoding/xml"
	"math"
	"strconv"
)

// xmlFlexInt unmarshals XML text as int16, tolerating float notation ("711.0", "143.56").
type xmlFlexInt int16

func (f *xmlFlexInt) UnmarshalText(text []byte) error {
	s := string(text)
	if v, err := strconv.ParseInt(s, 10, 16); err == nil {
		*f = xmlFlexInt(v)
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = xmlFlexInt(math.Round(v))
	return nil
}

// xmlFlexIntLarge is like xmlFlexInt but for int (calories and implausible power
// can exceed the int16 range).
type xmlFlexIntLarge int

func (f *xmlFlexIntLarge) UnmarshalText(text []byte) error {
	s := string(text)
	if v, err := strconv.ParseInt(s, 10, 32); err == nil {
		*f = xmlFlexIntLarge(v)
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = xmlFlexIntLarge(math.Round(v))
	return nil
}

// TCX XML structures

type tcxDatabase struct {
	XMLName    xml.Name      `xml:"TrainingCenterDatabase"`
	Activities tcxActivities `xml:"Activities"`
}

type tcxActivities struct {
	Activity []tcxActivity `xml:"Activity"`
}

type tcxActivity struct {
	Sport   string     `xml:"Sport,attr"`
	ID      string     `xml:"Id"`
	Creator tcxCreator `xml:"Creator"`
	Laps    []tcxLap   `xml:"Lap"`
}

type tcxCreator struct {
	Name      string `xml:"Name"`
	ProductID int    `xml:"ProductID"`
}

type tcxLap struct {
	StartTime        string          `xml:"StartTime,attr"`
	TotalTimeSeconds *float64        `xml:"TotalTimeSeconds"`
	DistanceMeters   float64         `xml:"DistanceMeters"`
	MaximumSpeed     *float64        `xml:"MaximumSpeed"`
	Calories         xmlFlexIntLarge `xml:"Calories"`
	AvgHR            *tcxHRVal       `xml:"AverageHeartRateBpm"`
	MaxHR            *tcxHRVal       `xml:"MaximumHeartRateBpm"`
	AvgCadence       *xmlFlexInt     `xml:"Cadence"`
	Track            []tcxTrack      `xml:"Track"`
	Extensions       *tcxLapExt      `xml:"Extensions"`
}

type tcxTiming struct {
	Timer  *float64 `xml:"TimerSeconds"`
	Moving *float64 `xml:"MovingSeconds"`
}
type tcxLapExt struct {
	Timing *tcxTiming `xml:"urn:skadia:activity:1 Timing"`
	LX     *tcxLX     `xml:"LX"`
}

type tcxLX struct {
	AvgSpeed   *float64    `xml:"AvgSpeed"`
	AvgWatts   *xmlFlexInt `xml:"AvgWatts"`
	MaxWatts   *xmlFlexInt `xml:"MaxWatts"`
	MaxBikeCad *xmlFlexInt `xml:"MaxBikeCadence"`
	AvgRunCad  *xmlFlexInt `xml:"AvgRunCadence"`
	MaxRunCad  *xmlFlexInt `xml:"MaxRunCadence"`
}

type tcxTrack struct {
	Points []tcxTrackpoint `xml:"Trackpoint"`
}

type tcxHRVal struct {
	Value xmlFlexInt `xml:"Value"`
}

type tcxTrackpoint struct {
	Time      string       `xml:"Time"`
	Position  *tcxPosition `xml:"Position"`
	Altitude  *float64     `xml:"AltitudeMeters"`
	Distance  *float64     `xml:"DistanceMeters"`
	HR        *tcxHRVal    `xml:"HeartRateBpm"`
	Cadence   *xmlFlexInt  `xml:"Cadence"`
	Extension tcxTPExt     `xml:"Extensions"`
}

type tcxPosition struct {
	Lat float64 `xml:"LatitudeDegrees"`
	Lon float64 `xml:"LongitudeDegrees"`
}

type tcxTPExt struct {
	TPX tcxTPX `xml:"TPX"`
}

type tcxTPX struct {
	Watts *xmlFlexIntLarge `xml:"Watts"`
	Speed *float64         `xml:"Speed"`
}
