// The weather service's HTTP API, as the Python service serves it.
declare module "weather" {
  export interface ErrorResponse {
    error: string;
  }

  export interface ForecastDay {
    date: string;
    high_c: number;
    low_c: number;
    rain_percent: number;
  }

  export interface GetForecastResponse {
    location: string;
    days: ForecastDay[];
  }

  export interface User {
    id: number;
    name: string;
  }

  export interface SavedLocation {
    id: number;
    label: string;
    location: string;
    created_at: string;
  }

  export interface ListLocationsResponse {
    user: User;
    locations: SavedLocation[];
  }
}
