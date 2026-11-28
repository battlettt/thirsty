# 0004: Forecast the dry crossing with an exponential fit over the cycle

**Status:** accepted

## Context

"Your plant is dry" arrives too late to be useful: the owner may be out, and some plants are already stressed by then. The alert should come about a day before, while it is still convenient to water.

## Options

- **Threshold.** Alert when moisture drops below 30%. Simple, and always late: in the eval it fires a median 0.8 hours after the true crossing (smoothing plus the hourly upload).
- **Linear trend over the last 24 hours.** Easy to explain. But a pot does not dry in a straight line: the drier the soil, the more tightly the remaining water is held, so drying slows. A line through the fast early part predicts the crossing far too early. In the eval it warned a median 38.5 hours ahead against a 24-hour horizon and was more than 36 hours early in 58% of cycles: an alarm that cries wolf.
- **Exponential decay toward a residual,** `m(t) = r + (m0 - r) e^(-λt)`, fitted by least squares in log space over the whole current cycle (everything since the last watering, up to 4 days). Over 16+ hours it averages the day/night rhythm out. A new cycle without enough data borrows λ from the plant's previous cycle.
- **A learned model (gradient boosting, LSTM).** Would need real labelled data that does not exist yet, and would be harder to explain on a dashboard.

## Decision

Exponential, whole cycle. Warn once per cycle when the forecast crossing is within 24 hours; alert "dry" once when the median of the last 5 readings is below 30%. A rise of 8 points within 3 hours is a watering and starts a new cycle.

## Evidence

[docs/eval.md](../eval.md): 60 simulated plants, 45 days, 386 cycles that went dry. The exponential warned 6 hours or more ahead in 99.6% of them, median 21.8 hours ahead, more than 36 hours early in 5.7%. 12 hours before the crossing its forecast was off by 3.9 hours on average, against 6.2 for the linear trend.

## Consequences

- The model is only as good as the plant simulation it was tuned on. It has to be re-checked on a real pot.
- Because the forecast runs in data time, it works the same live and when a device is catching up after an outage: the ingest service evaluates each batch up to its own last reading.
- In cycles where the owner watered before 30% anyway, the forecast still warns in 92% of them. That is correct (the pot was heading there) but it is a notification an attentive owner did not need. A per-plant "remind me only below X" setting would be the fix.
