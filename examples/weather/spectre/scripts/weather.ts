import { ingress, type Text } from "spectre";
import type { ErrorResponse, GetForecastResponse, ListLocationsResponse } from "weather";

ingress.http("GET /v1/forecast").status(200).match<GetForecastResponse>();
ingress.http("GET /v1/users/{user_id}/locations").status(200).match<ListLocationsResponse>();
// Flask and Go write different pages for server errors, so compare only their status.
ingress.http("/").status((status) => status >= 500).match<Text>(({ status }) => ({ status }));
ingress.http("/").match<ErrorResponse>();
