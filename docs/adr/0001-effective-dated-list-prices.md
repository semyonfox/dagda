# ADR-0001. Effective-dated API list prices

A Dagda price measures what an API call would cost at published rates. A billing route identifies how the usage was paid for. Actual payments and estimates for monthly plans are separate totals. Usage without a verified rate remains visible in token counts and is excluded from cost.

## Where rates come from

Pricing sync prefers the vendor that makes the model, then infrastructure that serves otherwise unpriced open weights, then a reseller. The old alphabetical ordering sometimes picked a reseller even when the vendor's price was available. Pricing retains provider-specific rates for readers that know the route. An override for the generic model removes the bundled provider-specific rates for it so the explicit override takes effect.

A subscription plan lists its models at zero because the plan covers them. Those rows are not prices, so sync drops them and points a plan's model name at the vendor's API model when the vendor publishes the match. A moving plan name with no fixed model stays unpriced. When a vendor stops listing a model, its last verified card stays and a reseller cannot replace it. Z.ai's international card is the vendor price for GLM models, because the separate Zhipu listing converts the mainland yuan card.

Provider names in the dataset match names emitted by readers. Model aliases represent verified equivalences, including retired dated snapshots that the vendor published under the same underlying model. Dated snapshots missing from models.dev come from LiteLLM when the vendor and price match the undated model. A date that neither lists stays unpriced. An alias cannot shadow a real model. Substring matching once priced Codex review calls as Claude because their name contained an unrelated alias.

When equally ranked resellers quote the same list rate, sync prefers a card that also publishes a cache-read price. A different list rate can be a real markup. First-party overrides fill gaps in the upstream list and stop winning once the vendor publishes its own card there.

## Which rate applies

Keep the rate series by effective date so a new price leaves earlier usage priced as it was. Interpret effective dates in the same local calendar as the report. An older call outside the known series uses the earliest verified card and the report discloses that substitution. A model removed upstream keeps the price history for its older calls.

The dataset holds whole days, because released versions download it and read nothing finer. A few vendors published the hour of a switch. The reader knows those by vendor, model and date. Older versions apply the new price from the start of that day. Sync keeps a history checked against vendor pages in `firstparty_history.json`, for changes a daily snapshot misses or dates wrongly. An announced future price is stored under its own date, so an offline copy changes price on the right day. The cost is that v0.8.0 prices a call with no date at the last row, even a future one. Sync warns when a vendor in that file changes a price the file doesn't mention, and when a dated name no longer matches the price of the model it points at.

Older snapshots can establish that a known first-party rate was already in force. They cannot establish a different historical price because the old sync mixed in resellers. Within a day, the last quote wins. Brief reversals in reseller quotes are noise. A card that suddenly changes from paid to free needs review.

Filling in a previously unpublished cache or faster-tier price on an otherwise unchanged card corrects the old card. It does not show that the price just changed. Priority and ultrafast prices come from per-model OpenAI cards via LiteLLM because models.dev does not publish them. Only OpenAI entries for the standard model ID qualify, and a faster-tier card must cost more than standard. An unavailable LiteLLM list leaves published cards in place.

## Applying a card

Select a long-context tier using the measured prompt size including cached input. Session totals do not carry that evidence and use base prices. One-hour Claude cache writes are a subset of cache writes and cost twice the applicable input rate. When a Claude long-context card omits cache-read prices, scale the base cache rate by the published input multiplier. For other cards, an omitted tier cache price falls back to the base card.

A card holds one long-context threshold. Where a vendor has more, each further threshold is a card of its own under the provider name and the previous threshold, such as `alibaba@32000`. Its base prices repeat the long-context prices of the card before it, and it is ignored when they stop matching. A new field would have made older versions reread the whole dataset on every run. When a vendor drops a threshold, a row with no threshold ends the series on that date and earlier calls keep the old one.

A published price list can omit a cached-input price. Charge the input rate, as no discount was published. An explicit zero stays free.

Anthropic charges 1.1 times every token rate when a call is pinned to US inference. The multiplier needs both the Anthropic provider and the region recorded on the call.

Provider schedules use UTC half-open intervals and index Monday as zero. Unknown call times take the off-peak side. Service-tier cards come from the provider when available. Any fallback multiplier reflects the provider's tier contract, so an unknown provider or tier carries the standard rate.
