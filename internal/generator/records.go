package generator

import "time"

// Fixed offsets from the instruction moment for the downstream events in the
// happy path. They exist so LMS booking and bank settlement land after the
// originator instruction without adding a stream dependency for something
// this small; the instruction's own minute-of-day already came from the
// timing stream.
const (
	lmsBookingOffset     = 30 * time.Minute
	bankSettlementOffset = 90 * time.Minute
	receivedOffset       = 2 * time.Minute
)

// OriginatorRecord carries every field brief §5 requires of the originator
// feed.
type OriginatorRecord struct {
	InstructionID   string
	LoanReference   string
	Partner         string
	InstructionTime string
	ReceivedTime    string
	Amount          string
	Currency        string
	Status          string
	Batch           string
}

// LMSRecord carries every field brief §5 requires of the LMS feed.
type LMSRecord struct {
	BookingID      string
	InternalLoanID string
	PartnerLoanRef string
	BookingTime    string
	BookedAmount   string
	Currency       string
	Status         string
	Batch          string
}

// BankRecord carries every field brief §5 requires of the bank/settlement
// feed.
type BankRecord struct {
	TransactionRef       string
	LinkedInstructionRef string // empty where absent, per brief §5
	ValueTime            string
	DebitAmount          string
	Status               string
	ReversalRef          string // empty unless this row is a reversal
	Batch                string
}

func batchID(partner, businessDate, source string) string {
	return partner + "-" + businessDate + "-" + source
}

func buildOriginator(inst Instruction, quirk Quirk, loc *time.Location, instructionID string) (OriginatorRecord, error) {
	moment, err := businessMoment(inst.BusinessDate, inst.InstructionMinute, loc)
	if err != nil {
		return OriginatorRecord{}, err
	}
	return OriginatorRecord{
		InstructionID:   instructionID,
		LoanReference:   inst.PartnerLoanRef,
		Partner:         inst.Partner,
		InstructionTime: formatTime(moment, quirk.Time),
		ReceivedTime:    formatTime(moment.Add(receivedOffset), quirk.Time),
		Amount:          formatAmount(inst.AmountPaise, quirk.Amount),
		Currency:        inst.Currency,
		Status:          "COMPLETED",
		Batch:           batchID(inst.Partner, inst.BusinessDate, "originator"),
	}, nil
}

func buildLMS(inst Instruction, quirk Quirk, loc *time.Location, internalLoanID, bookingID string) (LMSRecord, error) {
	moment, err := businessMoment(inst.BusinessDate, inst.InstructionMinute, loc)
	if err != nil {
		return LMSRecord{}, err
	}
	return LMSRecord{
		BookingID:      bookingID,
		InternalLoanID: internalLoanID,
		PartnerLoanRef: inst.PartnerLoanRef,
		BookingTime:    formatTime(moment.Add(lmsBookingOffset), quirk.Time),
		BookedAmount:   formatAmount(inst.AmountPaise, quirk.Amount),
		Currency:       inst.Currency,
		Status:         "BOOKED",
		Batch:          batchID(inst.Partner, inst.BusinessDate, "lms"),
	}, nil
}

// buildBank builds a single settlement leg for amountPaise (which may be the
// full instruction amount, or one leg of a split). linkedInstructionRef is
// empty for unreferenced splits and decoys.
func buildBank(inst Instruction, quirk Quirk, loc *time.Location, transactionRef, linkedInstructionRef string, amountPaise int64) (BankRecord, error) {
	moment, err := businessMoment(inst.BusinessDate, inst.InstructionMinute, loc)
	if err != nil {
		return BankRecord{}, err
	}
	return BankRecord{
		TransactionRef:       transactionRef,
		LinkedInstructionRef: linkedInstructionRef,
		ValueTime:            formatTime(moment.Add(bankSettlementOffset), quirk.Time),
		DebitAmount:          formatAmount(amountPaise, quirk.Amount),
		Status:               "SETTLED",
		Batch:                batchID(inst.Partner, inst.BusinessDate, "bank"),
	}, nil
}
