import { Routes, Route, Navigate } from 'react-router-dom'
import Sidebar from './components/Sidebar'
import Dashboard from './pages/Dashboard'
import Agents from './pages/Agents'
import AgentDetail from './pages/AgentDetail'
import Builder from './pages/Builder'
import Tasks from './pages/Tasks'
import Transfers from './pages/Transfers'
import Credentials from './pages/Credentials'
import Settings from './pages/Settings'
import Flows from './pages/Flows'
import Sensors from './pages/Sensors'
import Network from './pages/Network'
import Login from './pages/Login'
import HostBadge from './components/HostBadge'
import { getToken } from './api/client'
import { TransfersActivityProvider } from './transfers/activity'

export default function App() {
  const token = getToken()

  // If not authenticated, show the login page.
  if (!token) {
    return <Login />
  }

  return (
    <TransfersActivityProvider>
      <div className="app-layout">
        <Sidebar />
        <div className="main-content">
          {/* P18-06: shell-level host badge, rendered ONCE above <Routes> so it
              rides on every page. Per-page headers are drift — never add one. */}
          <HostBadge variant="shell" />
          <Routes>
            <Route path="/" element={<Dashboard />} />
            <Route path="/agents" element={<Agents />} />
            <Route path="/agents/:id" element={<AgentDetail />} />
            {/* P41-02: relayed ids contain slashes; the raw (un-encoded) URL must
                reach the same detail page instead of falling through to `*`. */}
            <Route path="/agents/*" element={<AgentDetail />} />
            <Route path="/builds" element={<Builder />} />
            {/* Profiles are presets inside Builder (P18-05). The old URL keeps
                working: it redirects into the preset strip. */}
            <Route path="/profiles" element={<Navigate to="/builds?presets=1" replace />} />
            <Route path="/tasks" element={<Tasks />} />
            <Route path="/transfers" element={<Transfers />} />
            <Route path="/credentials" element={<Credentials />} />
            <Route path="/flows" element={<Flows />} />
            <Route path="/sensors" element={<Sensors />} />
            <Route path="/network" element={<Network />} />
            <Route path="/settings" element={<Settings />} />
            <Route path="*" element={<Navigate to="/" replace />} />
          </Routes>
        </div>
      </div>
    </TransfersActivityProvider>
  )
}