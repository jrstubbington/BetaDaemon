import { useEffect, useState } from 'react';
import { useDocumentVisible } from '../../hooks/useDocumentVisible';

const loadingPhrases = [
  "Reticulating splines...",
  "Solving Physiology ODEs...",
  "Calibrating insulin sensitivity...",
  "Searching for global bolus optimum...",
  "Estimating gastric emptying rate...",
  "Backpropagating LSTM errors...",
  "Consulting the pancreas...",
  "Modeling carbohydrate absorption...",
  "Crunching endogenous glucose production...",
  "Warming up the Hovorka equations...",
  "Tuning UVA/Padova constants...",
  "Calculating residual standard error...",
  "Evaluating multi-phase insulin kinetics...",
  "Simulating hepatic extraction...",
  "Deriving beta-cell responsiveness...",
  "Aligning subcutaneous delays...",
  "Integrating glucose-insulin dynamics...",
  "Optimizing objective function...",
  "Applying Nelder-Mead simplex...",
  "Scaling physiological bounds...",
  "Bypassing the liver...",
  "Negotiating with glucose receptors...",
  "Checking interstitial fluid levels...",
  "Predicting the future...",
  "Generating multi-horizon forecasts...",
  "Computing optimal wait times..."
];

const SimsLoadingScreen = () => {
  const [mainText, setMainText] = useState(loadingPhrases[1]);
  const [subText, setSubText] = useState(loadingPhrases[3]);
  const isDocumentVisible = useDocumentVisible();

  useEffect(() => {
    if (!isDocumentVisible) return;
    const mainInterval = setInterval(() => {
      setMainText(loadingPhrases[Math.floor(Math.random() * loadingPhrases.length)]);
    }, 2800);

    const subInterval = setInterval(() => {
      setSubText(loadingPhrases[Math.floor(Math.random() * loadingPhrases.length)]);
    }, 1400);

    return () => {
      clearInterval(mainInterval);
      clearInterval(subInterval);
    };
  }, [isDocumentVisible]);

  return (
    <div className="loading-screen">
      <div className="loader-spinner"></div>
      <h2 className="sims-main-text">{mainText}</h2>
      <p className="sims-sub-text">{subText}</p>
    </div>
  );
};

export default SimsLoadingScreen;
