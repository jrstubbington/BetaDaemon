import React from 'react';
import { Zap, Activity, Clock, TrendingUp, BookOpen, LayoutDashboard } from 'lucide-react';
import type { TabId } from '../types';

interface NavigationProps {
  activeTab: TabId;
  onTabChange: (tab: TabId) => void;
}

const tabs: { id: TabId; label: string; icon: React.ReactNode }[] = [
  { id: 'dashboard', label: 'Dashboard', icon: <LayoutDashboard size={18} /> },
  { id: 'optimize', label: 'Optimize', icon: <Zap size={18} /> },
  { id: 'log', label: 'Log Data', icon: <Activity size={18} /> },
  { id: 'history', label: 'History', icon: <Clock size={18} /> },
  { id: 'leaderboard', label: 'Ranks', icon: <TrendingUp size={18} /> },
  { id: 'physiology', label: 'Profile', icon: <Activity size={18} /> },
  { id: 'logbook', label: 'Logbook', icon: <BookOpen size={18} /> },
];

const Navigation: React.FC<NavigationProps> = ({ activeTab, onTabChange }) => {
  return (
    <nav className="tab-nav" role="tablist" aria-label="Main navigation">
      {tabs.map((tab) => (
        <button
          key={tab.id}
          className={`tab-btn ${activeTab === tab.id ? 'active' : ''}`}
          onClick={() => onTabChange(tab.id)}
          role="tab"
          aria-selected={activeTab === tab.id}
          aria-controls={`panel-${tab.id}`}
        >
          {tab.icon}
          <span>{tab.label}</span>
        </button>
      ))}
    </nav>
  );
};

export default Navigation;
