package generator

import "time"

// applyRecordAnomaly builds inst's three source records and perturbs exactly
// one of them according to class, then appends everything — including the
// ground truth entry — to res. Each class is applied to at most one
// instruction per call, so callers control fan-out by how many instructions
// they route here.
func applyRecordAnomaly(class string, inst Instruction, quirk Quirk, loc *time.Location, res *Result) {
	o, l, b, err := buildTriple(inst, quirk, loc)
	if err != nil {
		return
	}

	desc := ""
	switch class {
	case ClassMissing:
		// The settlement leg never arrives; originator and LMS still do.
		desc = "bank settlement record never arrived for this instruction"
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)

	case ClassDuplicate:
		desc = "the same business event was submitted twice by the originator, under two instruction ids"
		dup := o
		dup.InstructionID = o.InstructionID + "-DUP"
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o, dup)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
		res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)

	case ClassAmountMismatch:
		deltaPaise := int64(137) // fixed, deliberate: a mismatch large enough to never round away
		b.DebitAmount = formatAmount(inst.AmountPaise+deltaPaise, quirk.Amount)
		desc = "bank debit amount differs from the instructed amount"
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
		res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)

	case ClassStatusMismatch:
		l.Status = "CANCELLED"
		desc = "LMS reports CANCELLED while the originator and bank show completion"
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
		res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)

	case ClassTiming:
		moment, err := businessMoment(inst.BusinessDate, inst.InstructionMinute, loc)
		if err == nil {
			// Pushed well past any plausible cut-off + grace window, but still
			// inside the same or next business day.
			b.ValueTime = formatTime(moment.Add(20*time.Hour), quirk.Time)
		}
		desc = "bank settlement lands after the reconciliation window closes"
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
		res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)

	case ClassReferenceMismatch:
		b.LinkedInstructionRef = b.LinkedInstructionRef + "-STALE"
		desc = "bank's linked instruction reference does not match any originator instruction id"
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
		res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)

	case ClassSchemaDrift:
		l.InternalLoanID = "" // a required §5 field, absent — a contract breach
		desc = "LMS record is missing the required internal_loan_id field"
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
		res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)

	default:
		return
	}

	res.GroundTruth = append(res.GroundTruth, groundTruth(class, inst.BusinessEventID, inst.Partner, inst.BusinessDate, desc, nil))
}
