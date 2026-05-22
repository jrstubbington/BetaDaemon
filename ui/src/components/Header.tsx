import React from 'react';
import { Moon, Sun } from 'lucide-react';

interface HeaderProps {
  theme: string;
  toggleTheme: () => void;
}

const Header: React.FC<HeaderProps> = ({ theme, toggleTheme }) => {
  return (
    <header className="header">
      <div className="header-brand">
        <img
          src="/logo.png"
          alt="BetaDaemon"
          className="header-logo"
        />
        <div>
          <h1>BetaDaemon</h1>
          <span className="header-subtitle">Command Center</span>
        </div>
      </div>
      <div className="header-actions">
        <button
          className="theme-toggle"
          onClick={toggleTheme}
          aria-label={`Switch to ${theme === 'dark' ? 'light' : 'dark'} mode`}
        >
          {theme === 'dark' ? <Sun size={20} /> : <Moon size={20} />}
        </button>
      </div>
    </header>
  );
};

export default Header;
