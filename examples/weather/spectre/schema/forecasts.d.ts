// The forecast provider's API, which the weather service calls.
declare module "forecasts" {
  export interface FetchForecastRequest {
    location: string;
  }
}
