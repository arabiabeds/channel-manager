import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState } from "react";
import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";
import { ApiError } from "./api/client";
import { AuthProvider, useAuth } from "./auth/AuthContext";
import { Shell } from "./components/Shell";
import { ErrorState, Loading } from "./components/states";
import { I18nProvider, useT } from "./lib/i18n";
import { EventDetailPage } from "./screens/EventDetailPage";
import { EventsPage } from "./screens/EventsPage";
import { HotelDetailPage } from "./screens/HotelDetailPage";
import { HotelsPage } from "./screens/HotelsPage";
import { IncidentsPage } from "./screens/IncidentsPage";
import { LoginPage } from "./screens/LoginPage";
import { OverviewPage } from "./screens/OverviewPage";
import { ReservationDetailPage } from "./screens/ReservationDetailPage";
import { ReservationsPage } from "./screens/ReservationsPage";
import { StopSaleGridPage, StopSalePage } from "./screens/StopSalePage";

const ROUTER_FUTURE = { v7_startTransition: true, v7_relativeSplatPath: true } as const;

function makeQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: (count, err) => !(err instanceof ApiError && err.status >= 400 && err.status < 500) && count < 2,
        refetchOnWindowFocus: true,
        staleTime: 5_000,
      },
      mutations: { retry: false },
    },
  });
}

function NotFound() {
  const t = useT();
  return <ErrorState title={t("app.notFound")} error={new Error(t("app.notFoundText"))} />;
}

function AppRoutes() {
  const { state, retry } = useAuth();
  const t = useT();
  if (state.kind === "loading") return <Loading label={t("app.checkingSession")} />;
  if (state.kind === "error") {
    return <main className="mx-auto max-w-[40rem] p-6"><ErrorState title={t("app.unreachable")} error={state.error} onRetry={retry} /></main>;
  }
  if (state.kind === "anonymous") return <LoginPage expired={state.expired} />;
  return (
    <Shell>
      <Routes>
        <Route path="/" element={<OverviewPage />} />
        <Route path="/hotels" element={<HotelsPage />} />
        <Route path="/hotels/:id" element={<HotelDetailPage />} />
        <Route path="/reservations" element={<ReservationsPage />} />
        <Route path="/reservations/:code/:seq" element={<ReservationDetailPage />} />
        <Route path="/stop-sale" element={<StopSalePage />} />
        <Route path="/stop-sale/:hotel" element={<StopSaleGridPage />} />
        <Route path="/events" element={<EventsPage />} />
        <Route path="/events/:source/:sha" element={<EventDetailPage />} />
        <Route path="/incidents" element={<IncidentsPage />} />
        <Route path="/login" element={<Navigate to="/" replace />} />
        <Route path="*" element={<NotFound />} />
      </Routes>
    </Shell>
  );
}

export function App() {
  const [qc] = useState(makeQueryClient);
  return (
    <BrowserRouter future={ROUTER_FUTURE}>
      <I18nProvider>
        <QueryClientProvider client={qc}>
          <AuthProvider>
            <AppRoutes />
          </AuthProvider>
        </QueryClientProvider>
      </I18nProvider>
    </BrowserRouter>
  );
}
