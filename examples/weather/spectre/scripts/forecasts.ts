import { egress } from "spectre";
import type { FetchForecastRequest } from "forecasts";

egress.http("GET forecasts.example/v1/forecasts/{location}").match<FetchForecastRequest>();
