import React from 'react';
import { Zap } from 'lucide-react';

interface NotificationProps {
  message: string;
  type: 'success' | 'error';
}

const Notification: React.FC<NotificationProps> = ({ message, type }) => {
  return (
    <div
      className="notification"
      style={{ borderColor: type === 'error' ? '#ef4444' : 'var(--accent-primary)' }}
      role="alert"
    >
      <Zap size={20} color={type === 'error' ? '#ef4444' : 'var(--accent-primary)'} />
      <span>{message}</span>
    </div>
  );
};

export default Notification;
